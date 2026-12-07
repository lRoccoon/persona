package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sync/semaphore"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/memtrim"
	"github.com/nwverse/persona/server/internal/rpc"
)

// putEntry lazily allocates a registry on its first write. The caller holds its registry lock.
func putEntry[K comparable, V any](dst *map[K]V, key K, value V) {
	if *dst == nil {
		*dst = make(map[K]V)
	}
	(*dst)[key] = value
}

// The manager bus carries bidirectional JSON-line RPC over authenticated WebSockets. Only the current connection may publish.

// busCall returns a typed RPC error to its caller and receives at least an empty JSON object.
type busCall func(h *Hub, ctx context.Context, c *busConn, params json.RawMessage) (any, error)

// busEvent takes one event a service published. It runs in the connection's read loop, so it must not block.
type busEvent func(h *Hub, c *busConn, params json.RawMessage)

var (
	busMethods = map[string]busCall{}
	busEvents  = map[string]busEvent{}
)

// handleBus registers a post-handshake method at init.
func handleBus(method string, fn busCall) {
	if _, dup := busMethods[method]; dup || method == busHello {
		panic("bus: method registered twice: " + method)
	}
	busMethods[method] = fn
}

// handleTypedBus binds wire types while preserving each method's invalid-parameter error prefix.
func handleTypedBus[P, R any](method buswire.Method[P, R], invalidPrefix string, fn func(*Hub, context.Context, *busConn, P) (R, error)) {
	handleTypedBusWithDecoder(method, func(_ *busConn, params json.RawMessage) (P, error) {
		var p P
		if err := json.Unmarshal(params, &p); err != nil {
			return p, &rpc.Error{Code: bus.CodeInvalidParams, Message: invalidPrefix + err.Error()}
		}
		return p, nil
	}, fn)
}

func handleTypedBusWithDecoder[P, R any](method buswire.Method[P, R], decode func(*busConn, json.RawMessage) (P, error), fn func(*Hub, context.Context, *busConn, P) (R, error)) {
	handleBus(method.Name, func(h *Hub, ctx context.Context, c *busConn, params json.RawMessage) (any, error) {
		p, err := decode(c, params)
		if err != nil {
			return nil, err
		}
		out, err := fn(h, ctx, c, p)
		if err != nil {
			return nil, err
		}
		return out, nil
	})
}

// handleBusEvent registers a one-way message at init.
func handleBusEvent(event string, fn busEvent) {
	if _, dup := busEvents[event]; dup {
		panic("bus: event registered twice: " + event)
	}
	busEvents[event] = fn
}

func init() {
	handleBus(bus.MethodPing, func(*Hub, context.Context, *busConn, json.RawMessage) (any, error) { return map[string]any{}, nil })
}

// busHello is the handshake: the only call a connection may make before it went through.
const busHello = assistantwire.MethodHello

// busAssistant is the manager identity the assistant connects as.
const busAssistant = assistantwire.AssistantID

var errBusOffline = errors.New("not connected to the bus")

// errBusDropped marks a dispatched request whose outcome is unknown.
var errBusDropped = fmt.Errorf("dropped while the call was out: %w", errBusOffline)

type busState struct {
	audience               socketAudience // app-side recipients, guarded by Hub.mu
	mu                     sync.Mutex
	live                   map[*busConn]struct{} // every open connection, handshake or not
	current                map[string]*busConn   // the roster: identity id -> the connection whose handshake went through last
	stopping               bool
	settingsCopyAdmissions sync.Map // settingsCopyAdmissionKey -> *settingsCopyAdmission
	// Tests shorten these; zero is the protocol's (internal/bus).
	pingEvery, pingTimeout, helloTimeout time.Duration
	maxMessage                           int
	stats                                *busStats
	// idents keeps the identities instead of h.store (tests without Postgres).
	idents busStore
	// A failed lookup backs off new dials until storeDown (UnixNano).
	storeErrLog everyMinute
	storeDown   atomic.Int64
	voidErrLog  everyMinute
	// saidOld: the managers already said to be from before manager.json (no config.own), once each while the hub runs.
	saidOld map[string]bool
	// rosterGen numbers the roster changes (busRosterChanged): an older list never goes out after a newer one.
	rosterGen atomic.Uint64
	// needsYouDelay overrides the inbox-count debounce in tests.
	needsYouPush  bool
	needsYouDelay time.Duration
	// seen holds per-identity serialized SeeBusIdentity persistence state (including deferred writes during quiesce).
	seenMu sync.Mutex
	seen   map[string]*busSeenEntry
}

type busSeenEntry struct {
	mu      sync.Mutex // serializes SeeBusIdentity writes for this identity
	pending bool
	where   *db.BusIdentity
	gen     uint64
}

// busConn is one service connection.
type busConn struct {
	ctx             context.Context // canceled before disconnect persistence starts
	broadcasts      chan managerBroadcast
	broadcastBudget *semaphore.Weighted
	ident           db.BusIdentity
	ws              *websocket.Conn
	peer            *rpc.Peer
	helloed         chan struct{} // closed once a handshake went through
	once            sync.Once
	closing         sync.Once
	tokenRevoked    atomic.Bool // the identity was removed while the socket may still be closing

	lanesAllowed atomic.Bool // the accepted hello offered lanes

	// mutesSettled: its first word after the handshake was heard, and the mutes went once more (fleet_link.go).
	mutesSettled atomic.Bool
	// pinsSettled: likewise, for the hub's pins (fleet.pins, pinsSettle).
	pinsSettled atomic.Bool
	// deletedSettled: likewise, for the hub's session deletion notes (fleet.deleted_sessions, deletedSessionsSettle).
	deletedSettled atomic.Bool
	// clientsSettled: likewise, and it was told what the apps can take (fleet.clients, clientsSettle).
	clientsSettled atomic.Bool

	// proofKey authenticates extension requests relayed by this connection.
	proofKey string

	// extensionOwnerProfile is the latest accepted profile on this connection for legacy extension authorization.
	extensionOwnerProfile atomic.Pointer[assistantwire.Profile]

	// guarded by busState.mu
	presence busPresence
	replaced bool // a newer connection of the identity took over
	ended    bool
	// The two reported views expire with the connection.
	inboxNeedsYou *int
	countsView    json.RawMessage

	// roster is the managers event on its way to it (sendRoster): the newest list, its number and the one sent last.
	roster struct {
		mu         sync.Mutex
		want, sent uint64
		list       []busManagerBrief
		sending    bool // a rosterSender runs
	}
}

// busPresence is a connected identity as the roster has it: who, and where its handshake says it runs.
type busPresence struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	Name           string `json:"name"`
	Host           string `json:"host,omitempty"`
	MachineUID     string `json:"machine_uid,omitempty"`
	OS             string `json:"os,omitempty"`
	Arch           string `json:"arch,omitempty"`
	Deploy         string `json:"deploy,omitempty"`
	Version        string `json:"version,omitempty"`
	PendingRestart bool   `json:"pending_restart,omitempty"`
	// Capabilities are what its manager.hello names (assistantwire.Capability*).
	Capabilities []string `json:"capabilities,omitempty"`
	// Features are the loaded built-in modules' flags to expose through the hub hello.
	Features []string  `json:"features,omitempty"`
	Since    time.Time `json:"since"`
	// tasksKernel is the opt-in from the latest accepted snapshot on this connection.
	tasksKernel bool
}

// close sends the close frame saying why; the read loop then ends the connection.
func (c *busConn) close(code websocket.StatusCode, reason string) {
	c.closing.Do(func() { go func() { _ = c.ws.Close(code, reason) }() })
}

// storeDownFor is how long after a failed token lookup the bus answers 503 without another.
var storeDownFor = 2 * time.Second

// busLookupTimeout bounds a token lookup; one that runs out is the store not answering (storeDown).
var busLookupTimeout = 5 * time.Second

// everyMinute lets one thing through a minute (a log line).
type everyMinute struct {
	mu   sync.Mutex
	next time.Time
}

// Allow: the minute since the last one let through is over.
func (e *everyMinute) Allow(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.allowLocked(now)
}

func (e *everyMinute) allowLocked(now time.Time) bool {
	if now.Before(e.next) {
		return false
	}
	e.next = now.Add(time.Minute)
	return true
}

// busRoutes stays local to each hub and authenticates with service credentials.
func (h *Hub) busRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+bus.Path, h.serveBus)
	mux.HandleFunc("GET "+devicewire.DevelopmentPackagesPath+"/{commit}/{version}/{file}", h.serveDevelopmentPackage)
	h.relayRoutes(mux) // the manager's second channel: the connections relayed to it (devices_relay.go)
}

// busCaller authenticates the header token and applies the public-ingress failure budget.
func (h *Hub) busCaller(w http.ResponseWriter, r *http.Request) (db.BusIdentity, bool) {
	public := h.sourceOf(r) == sourcePublic
	if public && r.TLS == nil && !h.cfg.Security.AllowPublicPlaintext {
		h.securityError(w, r, http.StatusForbidden, "tls_required", 0)
		return db.BusIdentity{}, false
	}
	if public && h.authRateLimited(w, r, false) {
		return db.BusIdentity{}, false
	}
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if h.bus.storeDown.Load() > time.Now().UnixNano() {
		writeErrCode(w, http.StatusServiceUnavailable, bus.CodeStoreUnavailable, errors.New("the hub cannot check tokens right now"))
		return db.BusIdentity{}, false
	}
	// A disconnected caller cannot cancel the lookup and put the whole store into backoff.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), busLookupTimeout)
	ident, ok, err := h.busIdentity(lookup, tok)
	cancel()
	if err != nil && r.Context().Err() != nil {
		return db.BusIdentity{}, false // the client is gone: nobody to answer, and nothing said about the store
	}
	if err != nil {
		// A store outage is retryable and must never count as a bad credential.
		if h.bus.storeErrLog.Allow(time.Now()) {
			h.logf("bus: looking the token up: %v", err)
		}
		h.bus.storeDown.Store(time.Now().Add(storeDownFor).UnixNano())
		writeErrCode(w, http.StatusServiceUnavailable, bus.CodeStoreUnavailable, errors.New("the hub cannot check tokens right now"))
		return db.BusIdentity{}, false
	}
	if ok && ident.Role == bus.RoleManager { // the only role so far
		return ident, true
	}
	failures := 0
	if public {
		failures = h.devtok.failures.fail(authSourceKey(r), time.Now(), h.cfg.Security)
	}
	code := ""
	if strings.HasPrefix(tok, busTokenPrefix) {
		code = bus.CodeTokenRevoked // a bus token the hub has no identity for: revoked, or replaced by a new one
	}
	h.securityError(w, r, http.StatusUnauthorized, code, failures)
	return db.BusIdentity{}, false
}

func (h *Hub) serveBus(w http.ResponseWriter, r *http.Request) {
	ident, ok := h.busCaller(w, r)
	if !ok {
		return
	}
	if !h.enterWS() {
		http.Error(w, "hub stopping", http.StatusServiceUnavailable)
		return
	}
	defer h.wsHandlers.Done()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // services are not browsers: no Origin to check
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	// Keep reading until the reason-bearing close completes.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	limit := h.busMaxMessage()
	conn := bus.NewConn(ctx, ws)
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ") // the one busCaller took
	c := &busConn{ctx: ctx, ident: ident, proofKey: extwire.ProofKey(tok), ws: ws, peer: rpc.New("h", conn), helloed: make(chan struct{})}
	h.observeBus(c)
	bus.EnableManagerLanes(c.peer)
	c.peer.AcceptLanes = func() bool { return c.lanesAllowed.Load() && h.busCurrent(c) }
	c.peer.ReadLimit = limit
	c.peer.WriteLimit = limit
	c.peer.OnWriteRejected = func(kind, op string, size, max int) {
		h.logf("bus: [%s] rejected outgoing %s %s: %d bytes (limit %d)", ident.ID, kind, op, size, max)
	}
	// These manager calls can cancel their downstream work.
	c.peer.Cancels = map[string]bool{assistantwire.MethodFleetAsk: true, assistantwire.MethodFleetAskPrepared: true, extwire.MethodHubCall: true, devicewire.MethodFileCall: true, devicewire.MethodRetireCall: true, devicewire.MethodReadCall: true, devicewire.MethodSSHProbe: true, assistantwire.MethodSettingsCopyTarget: true}
	c.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return h.busRequest(ctx, c, method, params)
	}
	c.peer.OnEvent = func(event string, params json.RawMessage) { h.busEvent(c, event, params) }
	if !h.busAdd(c) {
		_ = ws.Close(websocket.StatusGoingAway, "hub stopping")
		return
	}
	defer h.busEnded(c)
	var workers sync.WaitGroup
	defer func() { cancel(); close(c.broadcasts); workers.Wait() }()
	c.broadcasts = make(chan managerBroadcast, 64)
	c.broadcastBudget = semaphore.NewWeighted(int64(limit))
	workers.Go(func() { h.drainBroadcasts(c) })
	workers.Go(func() {
		err := conn.Keepalive(ctx, c.peer, durationOr(h.bus.pingEvery, bus.PingEvery), durationOr(h.bus.pingTimeout, bus.PingTimeout))
		if ctx.Err() == nil {
			h.logf("bus: [%s] %v: hanging up", ident.ID, err)
			_ = ws.CloseNow()
		}
	})
	workers.Go(func() {
		limit := durationOr(h.bus.helloTimeout, bus.HelloTimeout)
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-c.helloed:
		case <-ctx.Done():
		case <-timer.C:
			h.logf("bus: [%s] no %s within %s: hanging up", ident.ID, busHello, limit)
			c.close(bus.CloseRefused, "no handshake in time")
		}
	})
	_ = c.peer.Serve(ctx, conn)
}

// The relay pool also accepts a non-positive timing override as "use the default".
func durationOr(d, fallback time.Duration) time.Duration { return cmp.Or(max(0, d), fallback) }

func (h *Hub) busMaxMessage() int {
	return cmp.Or(max(0, h.bus.maxMessage), bus.MaxMessage)
}

// busRequest is the connection's dispatcher: its handshake, then busMethods on the current connection only.
func (h *Hub) busRequest(ctx context.Context, c *busConn, method string, params json.RawMessage) (any, error) {
	if len(params) == 0 || string(params) == "null" {
		params = json.RawMessage(`{}`)
	}
	if method == busHello {
		return h.managerHello(ctx, c, params)
	}
	if !h.busCurrent(c) {
		return nil, &rpc.Error{Code: bus.CodeStaleConnection, Message: "say " + busHello + " on the current connection first"}
	}
	h.settleBus(c)
	fn, ok := busMethods[method]
	if !ok {
		return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown method " + clip(method, 80)}
	}
	return fn(h, ctx, c, params)
}

func (h *Hub) settleBus(c *busConn) {
	h.mutesSettle(c)
	h.pinsSettle(c)
	h.deletedSessionsSettle(c)
	h.clientsSettle(c)
}

func (h *Hub) busEvent(c *busConn, event string, params json.RawMessage) {
	if !h.busCurrent(c) {
		return // before the handshake, or replaced: not heard
	}
	h.settleBus(c)
	if f := busEvents[event]; f != nil {
		f(h, c, params)
	}
}

// refuse answers a handshake it will not take and hangs up a moment later, once the answer went out.
func (c *busConn) refuse(h *Hub, err error) (any, error) {
	h.logf("bus: [%s] %v: hanging up", c.ident.ID, err)
	time.AfterFunc(200*time.Millisecond, func() { c.close(bus.CloseRefused, "wrong identity") })
	return nil, &rpc.Error{Code: bus.CodeWrongIdentity, Message: err.Error()}
}

// busManagerHello contains the presence fields retained from manager.hello.
type busManagerHello struct {
	ID                     string   `json:"id"`
	Host                   string   `json:"host"`
	MachineUID             string   `json:"machine_uid,omitempty"`
	OS                     string   `json:"os"`
	Arch                   string   `json:"arch"`
	Deploy                 string   `json:"deploy"`
	Version                string   `json:"version"`
	PendingRestart         bool     `json:"pending_restart,omitempty"`
	Capabilities           []string `json:"capabilities"`
	Features               []string `json:"features"`
	ProjectReviewAppInputs *bool    `json:"project_review_app_inputs,omitempty"`
}

// busHelloReply hands this manager its roster, profile and owned machines.
type busHelloReply struct {
	Name     string            `json:"name"`
	Role     string            `json:"role"`
	Managers []busManagerBrief `json:"managers"`
	assistantwire.Hello
	assistantwire.BusLanesHello
	// Devices: hub.json's machines and what the manager that carries them needs (devices_handover.go); only to it.
	Devices *devicewire.Config `json:"devices,omitempty"`
}

type busManagerBrief struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	Online bool   `json:"online"`
}

func (h *Hub) managerHello(ctx context.Context, c *busConn, params json.RawMessage) (any, error) {
	var p busManagerHello
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	if p.ID != c.ident.ID {
		return c.refuse(h, fmt.Errorf("manager.hello says %q but the token is %q's", clip(p.ID, 64), c.ident.ID))
	}
	capabilities, cut := capabilityList(p.Capabilities)
	features, featuresCut := capabilityList(p.Features)
	if err := h.busAccept(ctx, c, busPresence{Host: clip(p.Host, 200), MachineUID: clip(strings.TrimSpace(p.MachineUID), 80),
		OS: clip(p.OS, 40), Arch: clip(p.Arch, 40), Deploy: clip(p.Deploy, 40), Version: clip(p.Version, 80),
		PendingRestart: p.PendingRestart, Capabilities: capabilities, Features: features}); err != nil {
		return nil, err
	}
	// Older managers cannot receive queued project-review inputs. A settings write failure must leave their connection usable.
	appInputs := p.ProjectReviewAppInputs != nil && *p.ProjectReviewAppInputs &&
		slices.Contains(p.Capabilities, assistantwire.CapabilityProjectReview)
	if err := h.setProjectReviewAppInputs(ctx, c.ident.ID, appInputs); err != nil {
		h.logf("bus: [%s] project review App inputs not saved: %v", c.ident.ID, err)
	}
	if slices.Contains(p.Capabilities, assistantwire.CapabilityProjectReview) {
		h.pokeProjectReviewOwners() // its rows, kept while it was away
	}
	for _, l := range []struct {
		what      string
		kept, cut []string
	}{{"capabilities", capabilities, cut}, {"features", features, featuresCut}} {
		if len(l.cut) > 0 {
			h.logf("bus: [%s] hello names %d %s and the hub keeps %d: dropped %s (raise maxManagerCapabilities)",
				c.ident.ID, len(l.kept)+len(l.cut), l.what, maxManagerCapabilities, strings.Join(l.cut[:min(len(l.cut), 8)], ", "))
		}
	}
	if c.ident.Role == bus.RoleManager && !slices.Contains(p.Capabilities, assistantwire.CapabilityConfigOwn) {
		h.bus.mu.Lock()
		said := h.bus.saidOld[c.ident.ID]
		putEntry(&h.bus.saidOld, c.ident.ID, true)
		h.bus.mu.Unlock()
		if !said {
			h.logf("bus: [%s] is from before manager.json (no %s): the hello no longer carries the manager's defaults "+
				"(owner, notes, Agents, knowledge base, models), so it runs on its built-in ones and its knowledge base "+
				"does not open; update it", c.ident.ID, assistantwire.CapabilityConfigOwn)
		}
	}
	reply := busHelloReply{Name: c.ident.Name, Role: c.ident.Role, Managers: h.busManagers(ctx), Hello: h.assistantHelloFor(ctx, c.ident.ID),
		Devices: h.devicesHello(c.ident.ID)}
	if c.ident.ID == assistantwire.AssistantID && p.Deploy != "child" { // elsewhere, or a service of its own
		reply.LegacyConfig = h.legacyConfig()
	}
	reply.BusLanes = slices.Contains(capabilities, assistantwire.CapabilityBusLanes)
	c.lanesAllowed.Store(reply.BusLanes)
	return reply, nil
}

// maxManagerCapabilities bounds how many capabilities the hub keeps from a manager's hello. A capability past it is
// dropped, so the feature it gates never starts (managerHello logs which). It is a capacity bound (names of at most 64
// bytes), not a ratchet: the built-in manager alone said 33 on 2026-11-24 and 57 on 2026-12-05, and
// TestManagerHelloCapabilitiesFit keeps 8 spare; raise it again when that test says so.
const maxManagerCapabilities = 96

// capabilityList bounds distinct nonempty names and returns overflow names for diagnostics.
func capabilityList(in []string) (out, cut []string) {
	for _, c := range in {
		if c = strings.TrimSpace(c); c == "" || len(c) > 64 || slices.Contains(out, c) || slices.Contains(cut, c) {
			continue
		}
		if len(out) < maxManagerCapabilities {
			out = append(out, c)
		} else {
			cut = append(cut, c)
		}
	}
	return out, cut
}

// busAccept makes c its identity's current connection, and hangs up the one it replaces.
func (p busPresence) where() *db.BusIdentity {
	return &db.BusIdentity{Host: p.Host, MachineUID: p.MachineUID, OS: p.OS, Arch: p.Arch, Deploy: p.Deploy, Version: p.Version}
}

func (h *Hub) busAccept(ctx context.Context, c *busConn, p busPresence) error {
	p.ID, p.Role, p.Name, p.Since = c.ident.ID, c.ident.Role, c.ident.Name, time.Now().UTC()
	h.bus.mu.Lock()
	if c.replaced || c.ended {
		h.bus.mu.Unlock()
		return &rpc.Error{Code: bus.CodeStaleConnection, Message: "a newer connection took over"}
	}
	old := h.bus.current[c.ident.ID]
	var prevPresence busPresence
	if old == c {
		prevPresence = c.presence
		p.Since = prevPresence.Since
		p.tasksKernel = prevPresence.tasksKernel
	}
	putEntry(&h.bus.current, c.ident.ID, c)
	c.presence = p
	if old != nil && old != c {
		old.replaced = true
	}
	h.bus.mu.Unlock()
	c.once.Do(func() { close(c.helloed) })
	if old == c {
		if prevPresence.Host != p.Host || prevPresence.MachineUID != p.MachineUID || prevPresence.OS != p.OS ||
			prevPresence.Arch != p.Arch || prevPresence.Deploy != p.Deploy || prevPresence.Version != p.Version {
			h.busSeen(ctx, c.ident.ID, p.where())
		} else if prevPresence.PendingRestart != p.PendingRestart || !slices.Equal(prevPresence.Capabilities, p.Capabilities) {
			h.tellManagers()
		}
		return nil // a second handshake on the same connection
	}
	if old != nil {
		old.close(bus.CloseReplaced, "replaced by a newer connection")
	}
	h.logf("bus: [%s] connected: host %q %s/%s, version %q", p.ID, p.Host, p.OS, p.Arch, p.Version)
	h.busSeen(ctx, c.ident.ID, p.where())
	h.busRosterChanged(ctx, c)
	if c.ident.ID == assistantwire.AssistantID {
		go h.assistantConnected()
	} else {
		h.managerReconnected(c.ident.ID) // its tools are asked for again (manager_state.go)
	}
	if c.ident.Role == bus.RoleManager {
		h.devicesConnected(c.ident.ID)    // its first report: the sessions the apps watch, watched again (devices_reports.go)
		if _, ok := h.mutesEvent(); !ok { // not in the hello's answer: handed over once they can be read (fleet_link.go)
			go h.mutesRetry(c.ident.ID)
		}
		if _, ok := h.pinsEvent(); !ok { // likewise for pins (fleet_link.go)
			go h.pinsRetry(c.ident.ID)
		}
		if _, ok := h.deletedSessionsEvent(); !ok { // likewise for deleted sessions (fleet_link.go)
			go h.deletedSessionsRetry(c.ident.ID)
		}
	}
	return nil
}

func (h *Hub) busAdd(c *busConn) bool {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if h.bus.stopping {
		return false
	}
	putEntry(&h.bus.live, c, struct{}{})
	return true
}

func (h *Hub) busEnded(c *busConn) {
	h.bus.mu.Lock()
	delete(h.bus.live, c)
	c.ended = true
	current := h.bus.current[c.ident.ID] == c
	if current {
		delete(h.bus.current, c.ident.ID)
	}
	h.bus.mu.Unlock()
	// Each of its connections, a replaced one too: a token its manager dropped while this one went could not be told.
	h.dropLeftManager(c.ident.ID)
	h.retireRelays(c.ident.ID, c) // its idle relay streams (extensions_relays.go)
	if current {
		h.extLost.lost(c.ident.ID, time.Now()) // its extensions may still call for a while (extensions_proof.go)
		h.logf("bus: [%s] disconnected", c.ident.ID)
		h.countsViewEnded(c) // the apps hear that its view stopped (counts_view.go); they keep the one they have
		if c.ident.Role == bus.RoleManager {
			go h.devicesGone(c.ident.ID) // its machines (devices_reports.go)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		h.busSeen(ctx, c.ident.ID, nil)
		h.busRosterChanged(ctx, nil)
	}
}

func (h *Hub) busCurrent(c *busConn) bool {
	return h.busConnOf(c.ident.ID) == c
}

// busConnOf is identity id's current connection, nil while it has none.
func (h *Hub) busConnOf(id string) *busConn {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	return h.bus.current[id]
}

// busRoster is who is connected now, by id.
func (h *Hub) busRoster() []busPresence {
	h.bus.mu.Lock()
	out := make([]busPresence, 0, len(h.bus.current))
	for _, c := range h.bus.current {
		out = append(out, c.presence)
	}
	h.bus.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// busManagers are the managers the hub has tokens for, and which of them are connected.
func (h *Hub) busManagers(ctx context.Context) []busManagerBrief {
	out := []busManagerBrief{}
	s := h.busStore()
	if s == nil {
		return out
	}
	list, err := h.busIdentities(ctx, s)
	if err != nil {
		h.logf("bus: identities: %v", err)
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	for _, b := range list {
		out = append(out, busManagerBrief{ID: b.ID, Name: b.Name, Role: b.Role, Online: h.bus.current[b.ID] != nil})
	}
	return out
}

// busRosterChanged publishes a numbered roster to every connection except the one receiving its hello.
func (h *Hub) busRosterChanged(ctx context.Context, except *busConn) {
	gen := h.bus.rosterGen.Add(1) // before the list: the list of a later change sees every change before it
	h.forgetIdentities()          // and it is read afresh
	list := h.busManagers(ctx)
	h.bus.mu.Lock()
	var to []*busConn
	for _, c := range h.bus.current {
		if c != except {
			to = append(to, c)
		}
	}
	h.bus.mu.Unlock()
	for _, c := range to {
		c.sendRoster(gen, list)
	}
}

// sendRoster coalesces pending generations without blocking the bus reader on a slow manager.
func (c *busConn) sendRoster(gen uint64, list []busManagerBrief) {
	r := &c.roster
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen <= r.want {
		return
	}
	r.want, r.list = gen, list
	if !r.sending {
		r.sending = true
		go c.rosterSender()
	}
}

// rosterSender writes c's queued list until the newest one went out (or failed: the connection is ending).
func (c *busConn) rosterSender() {
	ctx := cmp.Or(c.ctx, context.Background())
	r := &c.roster
	r.mu.Lock()
	for r.sent < r.want && ctx.Err() == nil {
		r.sent = r.want
		list := r.list
		r.mu.Unlock()
		_ = c.peer.NotifyContext(ctx, "managers", map[string]any{"managers": list})
		r.mu.Lock()
	}
	r.sending = false
	r.mu.Unlock()
}

// callBus supplies a default deadline for ordinary manager calls.
func (h *Hub) callBus(ctx context.Context, id, method string, params, out any) error {
	return h.callBusDetail(ctx, id, method, params, out, "")
}

func (h *Hub) callBusDetail(ctx context.Context, id, method string, params, out any, detail string) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, busCallTimeout)
		defer cancel()
	}
	return h.callBusAsIsDetail(ctx, id, method, params, out, detail)
}

// callBusAsIs preserves caller-owned deadlines, including unbounded human waits.
func (h *Hub) callBusAsIs(ctx context.Context, id, method string, params, out any) error {
	return h.callBusAsIsDetail(ctx, id, method, params, out, "")
}

func (h *Hub) callBusAsIsDetail(ctx context.Context, id, method string, params, out any, detail string) error {
	c := h.busConnOf(id)
	if c == nil {
		return fmt.Errorf("%s: %w", id, errBusOffline)
	}
	return c.callWithFrameDetail(ctx, method, params, out, detail)
}

// Call uses this exact connection and the caller's deadline.
func (c *busConn) Call(ctx context.Context, method string, params, out any) error {
	return c.callWithFrameDetail(ctx, method, params, out, "")
}

func (c *busConn) callWithFrameDetail(ctx context.Context, method string, params, out any, detail string) error {
	if params == nil {
		params = map[string]any{}
	}
	err := c.peer.CallWithFrameDetail(ctx, method, params, out, detail)
	switch {
	case errors.Is(err, rpc.ErrDropped):
		// The manager may already have read the request while its writer is still returning.
		if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
			if c.peer.Cancels[method] || method == devicewire.MethodCall {
				return err // deviceError must retain the caller's cancellation and RPC's dispatch marker.
			}
			return fmt.Errorf("%s: %w: %w", c.ident.ID, errBusDropped, err)
		}
		return fmt.Errorf("%s: %w", c.ident.ID, errBusDropped)
	case errors.Is(err, rpc.ErrClosed), errors.Is(err, rpc.ErrSuspended):
		return fmt.Errorf("%s: %w", c.ident.ID, errBusOffline)
	}
	return err
}

// notifyBus sends service id a one-way event on its current connection.
func (h *Hub) notifyBus(id, event string, params any) error {
	return h.notifyBusContext(context.Background(), id, event, params)
}

// notifyBusContext bounds waiting for the writer on the current connection.
func (h *Hub) notifyBusContext(ctx context.Context, id, event string, params any) error {
	c := h.busConnOf(id)
	if c == nil {
		return fmt.Errorf("%s: %w", id, errBusOffline)
	}
	return c.peer.NotifyContext(ctx, event, params)
}

// busHangUp cuts live and pre-handshake connections along with their relays.
func (h *Hub) busHangUp(id string, code websocket.StatusCode, reason string) {
	defer h.cutRelays(id, "")
	h.bus.mu.Lock()
	var cut []*busConn
	for c := range h.bus.live {
		if c.ident.ID == id {
			cut = append(cut, c)
		}
	}
	h.bus.mu.Unlock()
	for _, c := range cut {
		c.close(code, reason)
	}
}

// stopBus refuses new connections and returns the open ones, for the shutdown to close (stopWebSockets).
func (h *Hub) stopBus() []*busConn {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	h.bus.stopping = true
	return slices.AppendSeq(make([]*busConn, 0, len(h.bus.live)), maps.Keys(h.bus.live))
}

// busSeen serializes the latest presence per manager across quiesce and reconnects.
func (h *Hub) busSeen(ctx context.Context, id string, where *db.BusIdentity) {
	if h.managerStore() != nil {
		h.bus.seenMu.Lock()
		e := h.bus.seen[id]
		if e == nil {
			e = &busSeenEntry{}
			putEntry(&h.bus.seen, id, e)
		}
		if where != nil {
			snapshot := *where
			where = &snapshot
		}
		e.where = where
		e.pending = true
		e.gen++
		wantGen := e.gen
		h.bus.seenMu.Unlock()
		h.flushBusSeen(ctx, id, e, wantGen)
	}
	h.managersChanged()
}

func (h *Hub) flushBusSeen(ctx context.Context, id string, e *busSeenEntry, wantGen uint64) {
	if h.managerStore() == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	first := true
	for {
		h.bus.seenMu.Lock()
		if !e.pending {
			h.bus.seenMu.Unlock()
			return
		}
		where := e.where
		gen := e.gen
		e.pending = false
		h.bus.seenMu.Unlock()
		if !h.quiesce.beginOrDefer(func() {
			h.bus.seenMu.Lock()
			if e.gen == gen {
				e.pending = true
			}
			h.bus.seenMu.Unlock()
		}) {
			return
		}
		useCallerCtx := first && wantGen != 0 && gen == wantGen && ctx != nil && ctx.Err() == nil
		first = false
		s := h.managerStore()
		if s != nil {
			var wctx context.Context
			var cancel context.CancelFunc
			if useCallerCtx {
				wctx = ctx
			} else {
				// Only the originating write may use its caller's deadline.
				wctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			}
			if err := s.SeeBusIdentity(wctx, id, where); err != nil {
				h.logf("bus: [%s] roster: %v", id, err)
			}
			if cancel != nil {
				cancel()
			}
		}
		h.quiesce.end()
	}
}

func (h *Hub) resumeBusSeen() {
	if h.managerStore() == nil {
		return
	}
	h.bus.seenMu.Lock()
	todo := make(map[string]*busSeenEntry)
	for id, e := range h.bus.seen {
		if e.pending {
			todo[id] = e
		}
	}
	h.bus.seenMu.Unlock()
	if len(todo) == 0 {
		return
	}
	h.nodeWorkers.Go(func() {
		for id, e := range todo {
			h.flushBusSeen(nil, id, e, 0)
		}
	})
}

// busStore persists manager identities. A hub without one refuses bus connections.
type busStore interface {
	SaveBusIdentity(ctx context.Context, b db.BusIdentity, tokenHash string) error
	BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error)
	BusIdentities(ctx context.Context) ([]db.BusIdentity, error)
	DeleteBusIdentity(ctx context.Context, id string) (bool, error)
}

var _ busStore = (*db.DB)(nil)

func (h *Hub) busStore() busStore {
	if h.bus.idents != nil {
		return h.bus.idents
	}
	s, _ := h.store.(busStore)
	return s
}

// createBusToken rotates the secret while preserving the roster name and disconnecting the old token.
func (h *Hub) createBusToken(ctx context.Context, id, name string) (string, error) {
	s := h.busStore()
	if s == nil {
		return "", errors.New("no database")
	}
	if !busManagerID.MatchString(id) {
		return "", fmt.Errorf("bad manager id %q", id)
	}
	tok := busTokenPrefix + randomHex(24)
	name = clip(strings.TrimSpace(name), 80)
	if ms, ok := s.(managerStore); ok {
		// The name the user gave it stays (the hub makes the assistant a new token every start: managers.go).
		if b, err := ms.BusIdentityByID(ctx, id); err == nil && b != nil {
			name = cmp.Or(b.Name, name)
		}
	}
	ident := db.BusIdentity{ID: id, Role: bus.RoleManager, Name: name}
	if err := s.SaveBusIdentity(ctx, ident, hashToken(tok)); err != nil {
		return "", err
	}
	h.ownersChanged() // the roster kept (ownership.go) has it now
	h.busHangUp(id, bus.CloseRevoked, "its token was replaced")
	return tok, nil
}

// revokeBusToken removes identity id and hangs up its connections. False: there was none.
func (h *Hub) revokeBusToken(ctx context.Context, id string) (bool, error) {
	s := h.busStore()
	if s == nil {
		return false, errors.New("no database")
	}
	ok, err := s.DeleteBusIdentity(ctx, id)
	if err != nil {
		return false, err
	}
	if c := h.busConnOf(id); c != nil {
		c.tokenRevoked.Store(true)
	}
	h.todoAnswers.forgetManager(id)
	h.ownersChanged()      // the roster kept (ownership.go) no longer has it
	h.extRoster.forget(id) // not in the roster any more, from now on (extensions_proof.go)
	h.busHangUp(id, bus.CloseRevoked, "its token was revoked")
	return ok, nil
}

// busIdentity distinguishes an unknown token from a failed fresh lookup.
func (h *Hub) busIdentity(ctx context.Context, tok string) (db.BusIdentity, bool, error) {
	if !strings.HasPrefix(tok, busTokenPrefix) {
		return db.BusIdentity{}, false, nil
	}
	s := h.busStore()
	if s == nil {
		return db.BusIdentity{}, false, errors.New("no database")
	}
	b, err := s.BusIdentityByHash(ctx, hashToken(tok))
	if err != nil || b == nil {
		return db.BusIdentity{}, false, err
	}
	return *b, true, nil
}

// Stream large bodies on a second connection so uploads cannot stall bus pings or unrelated RPCs (#6574).

const (
	bodyStreamMin  = 1 << 20
	busCallTimeout = 2 * time.Minute
)

func (h *Hub) callHTTP(ctx context.Context, id string, req assistantwire.HTTPRequest, res *assistantwire.HTTPResponse) error {
	return h.callBufferedHTTP(ctx, id, "", req, nil, res)
}

func (h *Hub) callBufferedHTTP(ctx context.Context, id, route string, req assistantwire.HTTPRequest, blocks *inlineRelayBody, res *assistantwire.HTTPResponse) error {
	size := len(req.Body)
	if blocks != nil {
		size = blocks.size
	}
	caller, stream := h.httpCaller(ctx, id, size >= bodyStreamMin)
	if _, pinned := ctx.Value(taskConnectionKey{}).(taskConnection); !pinned {
		caller = h.managerCaller(id) // ordinary buffered calls get the default per-attempt timeout
	}
	if stream {
		chunks := slices.Chunk(req.Body, bus.BodyChunk)
		if blocks != nil {
			chunks = blocks.chunks
		}
		err := h.streamHTTP(ctx, id, caller, req, res, int64(size), func(ctx context.Context, c *websocket.Conn) bool {
			defer c.CloseNow()
			ctx = c.CloseRead(ctx)
			for b := range chunks {
				if c.Write(ctx, websocket.MessageBinary, b) != nil {
					return false
				}
			}
			_ = c.Close(websocket.StatusNormalClosure, "")
			return true
		}, nil)
		code := bodyRefusalCode(err)
		if code == "" {
			return err
		}
		h.logBodyRefusal(id, req, code)
	}
	return h.callHTTPEnvelope(ctx, caller, route, encodedHTTPBody(req, blocks), res, true)
}

func (h *Hub) httpCaller(ctx context.Context, id string, large bool) (buswire.Caller, bool) {
	if target, ok := ctx.Value(taskConnectionKey{}).(taskConnection); ok {
		return target.conn, large && target.bodyStream
	}
	return managerBusCaller{id: id, call: h.callBusAsIs}, large && h.managerCan(id, assistantwire.CapabilityHTTPBodyStream)
}

func (h *Hub) logBodyRefusal(id string, req assistantwire.HTTPRequest, code string) {
	h.logf("bus: [%s] %s %s: the body stream was turned down (%s), sent inline", id, req.Method, req.Path, code)
}

func bodyRefusalCode(err error) string {
	var coded *rpc.Error
	if errors.As(err, &coded) && (coded.Code == assistantwire.CodeBodyIncomplete || coded.Code == bus.CodeUnknownMethod) {
		return coded.Code
	}
	return ""
}

// managerCan: manager id's current connection named capability in its manager.hello.
func (h *Hub) managerCan(id, capability string) bool {
	return h.busWithCapability(id, capability) != nil
}

func (h *Hub) busWithCapability(id, capability string) *busConn {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if c := h.bus.current[id]; c != nil && slices.Contains(c.presence.Capabilities, capability) {
		return c
	}
	return nil
}

// streamHTTP joins the pump before its caller can release or rewind the body.
func (h *Hub) streamHTTP(ctx context.Context, id string, caller buswire.Caller, req assistantwire.HTTPRequest, res *assistantwire.HTTPResponse, size int64, pump func(context.Context, *websocket.Conn) bool, interrupt func()) error {
	rid, taken, drop := h.offerRelay(relayFor{manager: id})
	defer drop()
	pctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	var completed bool
	go func() {
		defer close(done)
		select {
		case <-pctx.Done():
		case t := <-taken:
			defer close(t.done)
			completed = pump(pctx, t.conn)
		}
	}()
	req.Body = nil
	req.BodyStream = &assistantwire.BodyStream{ID: rid, Size: size}
	err := caller.Call(ctx, assistantwire.MethodHTTPStreamed, req, res)
	stop()
	if interrupt != nil && bodyRefusalCode(err) == "" {
		interrupt()
	}
	<-done
	if !completed {
		if err == nil {
			err = fmt.Errorf("manager answered before request body completion: %w", errBusDropped)
		}
		if errors.Is(err, errBusDropped) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return rpc.NotSent(err) // the manager executes only after a normal body close
		}
	}
	return err
}

var relayChunks = sync.Pool{New: func() any { return new([bus.BodyChunk]byte) }}

// Limit the disk occupied by concurrent one-shot replay bodies (each is also route-limited).
var relaySpools = make(chan struct{}, 16)

type relayUpload struct {
	body     io.ReadCloser // MaxBytesReader over the original request
	reopen   func() (io.ReadCloser, error)
	size     int64
	file     *os.File
	prefix   int64  // bytes safely written to the anonymous file
	memory   []byte // suffix retained if anonymous storage is unavailable
	readErr  error
	consumed int64
	reading  atomic.Bool
}

// Preserve a readable prefix on disk if the volume fills mid-write.
func (u *relayUpload) retain(b []byte) {
	if u.file != nil && u.memory == nil {
		n, err := u.file.Write(b)
		u.prefix += int64(n)
		if err == nil {
			return
		}
		b = b[n:]
	}
	u.memory = append(u.memory, b...)
}

func (u *relayUpload) pump(ctx context.Context, c *websocket.Conn, timer *time.Timer, budget time.Duration) bool {
	defer c.CloseNow()
	ctx = c.CloseRead(ctx)
	if ctx.Err() != nil {
		return false
	}
	if u.reopen == nil {
		u.file, _ = openRelaySpool() // the route and spool permits bound a memory fallback
	}
	chunk := relayChunks.Get().(*[bus.BodyChunk]byte)
	defer relayChunks.Put(chunk)
	for ctx.Err() == nil {
		u.reading.Store(true)
		if ctx.Err() != nil {
			u.reading.Store(false)
			return false
		}
		n, err := readRelayBlock(u.body, chunk[:])
		u.reading.Store(false)
		if n > 0 {
			u.consumed += int64(n)
			if u.reopen == nil {
				u.retain(chunk[:n])
			}
		}
		if err != nil && err != io.EOF {
			if ctx.Err() == nil {
				u.readErr = err
			}
			return false
		}
		// Only EOF at the advertised length permits a normal close and execution.
		if u.consumed > u.size {
			return false
		}
		if n > 0 {
			timer.Reset(budget)
			err := c.Write(ctx, websocket.MessageBinary, chunk[:n])
			if !timer.Stop() || err != nil {
				return false
			}
		}
		if err == io.EOF {
			if u.consumed == u.size {
				timer.Reset(budget) // the manager may execute as soon as it reads the close
				_ = c.Close(websocket.StatusNormalClosure, "")
				return true
			}
			return false
		}
	}
	return false
}

// replay reconstructs the whole request, including bytes beyond an inaccurate Content-Length.
func (u *relayUpload) replay(ctx context.Context, w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if u.reopen != nil && u.consumed != 0 {
		b, err := u.reopen()
		if err != nil {
			return nil, err
		}
		defer b.Close()
		defer onRelayCancel(ctx, func() { _ = b.Close() })()
		return readRelayBytes(http.MaxBytesReader(w, b, relayLimit(r)), u.size)
	}
	var src io.Reader = u.body
	if len(u.memory) != 0 {
		src = io.MultiReader(bytes.NewReader(u.memory), src)
	}
	if u.file != nil {
		src = io.MultiReader(io.NewSectionReader(u.file, 0, u.prefix), src)
	}
	return readRelayBytes(src, u.size)
}

// onRelayCancel returns a cleanup that joins an interrupt already in flight.
func onRelayCancel(ctx context.Context, interrupt func()) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); interrupt() })
	return func() {
		if !stop() {
			<-done
		}
	}
}

func (h *Hub) relayUpload(ctx context.Context, caller buswire.Caller, id string, req assistantwire.HTTPRequest, res *assistantwire.HTTPResponse, w http.ResponseWriter, r *http.Request) (callErr, bodyErr error) {
	u := relayUpload{size: r.ContentLength, body: http.MaxBytesReader(w, r.Body, relayLimit(r)), reopen: r.GetBody}
	if u.reopen == nil {
		select {
		case relaySpools <- struct{}{}:
			defer func() { <-relaySpools }()
		case <-ctx.Done():
			return rpc.NotSent(ctx.Err()), nil
		}
	}
	defer func() {
		if u.file != nil {
			_ = u.file.Close()
		}
		if len(u.memory) != 0 {
			h.logf("bus: [%s] upload replay used memory because temporary storage was unavailable", id)
		}
	}()
	var once sync.Once
	interrupt := func() {
		if u.reading.Load() {
			once.Do(func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()); _ = r.Body.Close() })
		}
	}
	// A canceled HTTP/2 request or manager deadline must also release a blocked ingress read.
	defer onRelayCancel(ctx, interrupt)()
	callCtx, cancelCall := context.WithCancelCause(ctx)
	defer cancelCall(nil)
	// Only negotiation and execution have wall-clock budgets. The HTTP reader
	// already limits idle ingress, and the caller's own deadline applies throughout.
	timer := time.AfterFunc(busCallTimeout, func() { cancelCall(context.DeadlineExceeded) })
	defer timer.Stop()
	budget := relayHTTPTimeout(r.Pattern)
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline)
	}
	err := h.streamHTTP(callCtx, id, caller, req, res, u.size, func(pctx context.Context, c *websocket.Conn) bool {
		if !timer.Stop() {
			_ = c.CloseNow()
			return false
		}
		completed := u.pump(pctx, c, timer, budget)
		if u.readErr != nil {
			cancelCall(u.readErr)
		} else if !completed {
			timer.Reset(budget) // wait for a refusal after an incomplete relay
		}
		return completed
	}, interrupt)
	if u.readErr != nil {
		return nil, u.readErr
	}
	code := bodyRefusalCode(err)
	if code == "" {
		if errors.Is(err, context.Canceled) && context.Cause(callCtx) == context.DeadlineExceeded {
			if errors.Is(err, rpc.ErrNotSent) {
				return rpc.NotSent(context.DeadlineExceeded), nil
			}
			return context.DeadlineExceeded, nil
		}
		return err, nil
	}
	timer.Stop()
	u.reading.Store(true)
	if ctx.Err() != nil {
		u.reading.Store(false)
		return rpc.NotSent(ctx.Err()), nil
	}
	body, err := u.replay(ctx, w, r)
	u.reading.Store(false)
	if err != nil {
		return nil, err
	}
	h.logBodyRefusal(id, req, code)
	req.Body = body
	defer memtrim.AfterLarge(len(body))
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, relayHTTPTimeout(r.Pattern))
		defer cancel()
	}
	return h.callHTTPEnvelope(ctx, caller, r.Pattern, encodedHTTPBody(req, nil), res, false), nil
}
