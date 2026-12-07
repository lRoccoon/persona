package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var errAttestedSessionConflict = errors.New("session_id is already owned by a runtime")
var errOriginTokenRevoked = errors.New("origin_token was revoked during attestation")

// runtimeRegistry is the node's registry of connected runtimes.
type runtimeRegistry struct {
	mu     sync.Mutex
	serial int
	conns  map[int]*runtimeConn
	// Only a node-directed start can bind protected command input to a session.
	inputBindings map[string]*runtimeInputBinding
	// owner: session id -> the runtime listing it (the newest connection wins when two list the same id).
	owner map[string]*runtimeConn
	// watching: sessions the hub watches -> the last seq pushed for each, so a runtime that reconnects is asked to
	// watch them again from where the phone is.
	watching    map[string]int
	lastHistory map[string]string // the history each watched cursor belongs to
	// watchParents: the hub connection each watch belongs to, including a runtime-only watch before its transcript exists.
	watchParents map[string]context.Context
	// live: session id -> last non-nil SessionLive pushed to the hub by an external runtime (runtimes_live.go).
	live map[string]runtimeLiveEntry
	// known: session id -> the runtime that listed it or said it has it, kept after it leaves the list. A runtime
	// lists only its recent sessions (DSH: the latest 80 of thousands), but an older one is still its own: calls
	// about it go to that runtime, never to the terminal host as a Claude session to resume (that sent a DSH
	// session's message to herdr, on a machine without herdr).
	known map[string]knownSession
	// remoteSessions latches session IDs ever associated with a remote assistant runtime (caps.assistant &&
	// caps.remote_agent) so disconnects or ownership changes never drop the confirm-writes posture.
	remoteSessions map[string]struct{}
	// unclaimed: ids no connected runtime had when asked, until when not to ask again, and what the runtime whose own
	// id it is answered then (runtimeFor).
	unclaimed map[string]unclaimedID
	// unlisted: runtime id -> the Claude transcripts it names as sessions of its own that it does not list, kept a
	// while after it left (runtimeunlisted.go).
	unlisted map[string]unlistedOf
	// away: runtime id -> the rows of its last list whose conversation is a Claude transcript here, listed as not
	// running for a while after it left (runtimeaway.go).
	away map[string]awayOf
	// codexClaims: runtime id -> the Codex app-server instances it serves itself, which the node does not attach to,
	// kept for codexClaimKeep after it left (codex_instance_claims.go).
	codexClaims map[string]codexClaimsOf
	// logf reports what an operator should fix (a launcher two runtimes offer); nil: nowhere. warned: said once each.
	logf   func(format string, args ...any)
	warned map[string]bool
	// hostOff says a runtime is an engine host the serving node does not enable (Node.engineHostOff, set by attach):
	// its launchers are neither listed nor started. nil: every runtime may offer launchers.
	hostOff func(runtime string) bool
	// started: sessions the hub started through a runtime (session.start), by session id: the runtime that started
	// it and when. Another runtime that comes to run one (pi's companion starts sessions in pi-web) is told the hub
	// drove it (runtime.driven), so its cards go to the phone first as the starter's would.
	started     map[string]startedSession
	compactions map[string]*runtimeCompaction
	// agyWork: per-conversation Antigravity companion driving state, so the non-Linux presence fallback distinguishes
	// the companion's own turns and settling transcript exports from an external terminal agy (#14561).
	agyWork map[string]*agyCompanionTurn
	// lastInstance: runtime id -> most recent non-empty hello.Instance, used to distinguish same-instance reconnects
	// (whose persistent Assistant workers stay alive) from restarts/preemptions by a different instance.
	lastInstance map[string]string
	// originStarts holds single-use pending origin attestation tokens registered by assistantSendRuntime before
	// invoking session.start or session.send on a verified built-in companion.
	originStarts map[string]*pendingOriginStart
	// originEpoch tracks per-session monotonic revocation epochs so an in-flight attestSessionOrigin that
	// consumed a token before a concurrent demotion/close/interrupt cannot bind attestedPIDs after revocation.
	originEpoch     map[string]uint64
	originRevokeSeq uint64
	// originNow, originStartTTL, and originQueuedTTL are optionally set in unit tests for deterministic TTL checks.
	originNow       func() time.Time
	originStartTTL  time.Duration
	originQueuedTTL time.Duration
	// guestStarts holds single-use pending guest isolation attestation tokens registered before starting or sending
	// a guest/meeting.room conversation on a verified guest-isolated runtime (#20011).
	guestStarts map[string]*pendingGuestStart
	// closedWorkers retains still-alive worker OS PIDs across soft clears (omission, hub detach, companion
	// reconnect) and hard revocations (clearAttestedWorker, clearAttestedWorkerPID, demoteAttestedWorker, bind
	// overwrite) so a closing/revoked worker cannot impersonate Owner Assistant or bypass guestCaller while its
	// OS process is still alive. Keyed by worker PID; guarded by b.mu.
	closedWorkers map[int]closedAssistantWorker
}

const (
	// defaultOriginStartTTL bounds how long a single-use origin_token remains valid while a cold start,
	// agy_cold_start_gate wait, or in-flight send/compact/modes call completes attestation.
	defaultOriginStartTTL = runtimeStartBudget
	// defaultOriginQueuedTTL bounds how long a single-use origin_token for a queued inbox session.send
	// remains valid while waiting behind an active turn.
	defaultOriginQueuedTTL = 20 * time.Minute
	// maxPendingOriginStarts caps concurrent unconsumed originStarts entries to bound memory and lock scans.
	maxPendingOriginStarts = 256
	// maxOriginEpochs bounds idle per-session revocation epoch entries retained in memory.
	maxOriginEpochs = 4096
)

type pendingOriginStart struct {
	host              *runtimeConn
	token             string
	origin            string
	launcher          string
	cwd               string
	expectedSessionID string
	allowTransition   bool
	epoch             uint64
	expiresAt         time.Time
	consumed          bool
	aborted           bool
	attestedSessionID string
}

type pendingGuestStart struct {
	host              *runtimeConn
	token             string
	kind              string
	tools             []string
	launcher          string
	cwd               string
	roomSessionID     string
	expectedSessionID string
	epoch             uint64
	expiresAt         time.Time
	consumed          bool
	aborted           bool
	attestedSessionID string
}

// startedSession is who started a session for the hub, and when (runtimeRegistry.started).
type startedSession struct {
	runtime string
	at      time.Time
}

// drivenFor is how long after its start a session counts as driven from the hub (the runtime SDK's PHONE_DRIVEN_FOR).
const drivenFor = 6 * time.Hour

// maxStarted bounds runtimeRegistry.started; the oldest go first.
const maxStarted = 256

// noteStarted records that h started session id for the hub. Callers hold b.mu.
func (b *runtimeRegistry) noteStarted(h *runtimeConn, id string, now time.Time) {
	if b.started == nil {
		b.started = map[string]startedSession{}
	}
	b.started[id] = startedSession{runtime: h.hello.Runtime, at: now}
	for len(b.started) > maxStarted {
		oldest, at := "", now
		for k, v := range b.started {
			if !v.at.After(at) {
				oldest, at = k, v.at
			}
		}
		delete(b.started, oldest)
	}
}

// knownSession is the runtime a session belongs to, by the runtime's id (a reconnect is the same runtime).
type knownSession struct {
	runtime, label string
	remoteAgent    bool
	at             time.Time
}

// unclaimedID is an id no connected runtime had (runtimeRegistry.unclaimed): until when it is not asked about again,
// and the not-found of the runtime whose own id it is, when that one said so (nil otherwise).
type unclaimedID struct {
	until time.Time
	gone  error
}

// maxKnown bounds the remembered sessions; the oldest go first.
const maxKnown = 8192

func newRuntimeRegistry() *runtimeRegistry {
	return &runtimeRegistry{conns: map[int]*runtimeConn{}, owner: map[string]*runtimeConn{}, watching: map[string]int{},
		lastHistory: map[string]string{}, watchParents: map[string]context.Context{}, known: map[string]knownSession{},
		remoteSessions: map[string]struct{}{}, unclaimed: map[string]unclaimedID{}, warned: map[string]bool{},
		lastInstance: map[string]string{}, originStarts: map[string]*pendingOriginStart{},
		guestStarts: map[string]*pendingGuestStart{}}
}

// setHostOff replaces how launcher ownership excludes engine runtimes the serving node does not enable.
func (b *runtimeRegistry) setHostOff(off func(runtime string) bool) {
	b.mu.Lock()
	b.hostOff = off
	b.mu.Unlock()
}

// warnOnce logs a message once per key. Callers hold b.mu.
func (b *runtimeRegistry) warnOnce(key, format string, args ...any) {
	if b.logf == nil || b.warned[key] {
		return
	}
	b.warned[key] = true
	b.logf(format, args...)
}

// withShell merges runtime launchers with the login shell's, replacing only discovered CLI fallbacks. An explicit
// shell definition keeps its name (runtimeStart), so the form lists it once. Where the start's host is an
// engine runtime that runs only its own launchers, its list is its own and it runs its provider of the name
// (engineHostLaunchers, runtimeOfIn; runtimes_samekind.go). Logged once per name.
func (b *runtimeRegistry) withShell(runtime, shell []proto.Launcher) []proto.Launcher {
	names := map[string]int{}
	for i, l := range shell {
		names[l.Name] = i
	}
	out := slices.Clone(shell)
	agyAssistant := false
	for _, l := range runtime {
		if l.Source == agyAgent && l.Name == agyAgent && l.Agent == agyAgent && l.Assistant && b.discoveredAgyAssistant() != nil {
			agyAssistant = true
		}
		if i, exists := names[l.Name]; exists {
			if shell[i].RuntimeFallback || pathWrapperOf(shell[i], l) {
				out[i] = l
				continue
			}
			b.mu.Lock()
			b.warnOnce("shell launcher "+l.Name, "runtime %s: launcher %q has the name of a launcher in the login shell, which a start in a terminal host "+
				"runs instead; a start whose host is %s runs its own", l.Source, l.Name, l.Source)
			b.mu.Unlock()
			continue
		}
		out = append(out, l)
	}
	if agyAssistant {
		for i, l := range out {
			if l.Name != agyAgent && l.Agent == agyAgent && !l.RemoteAgent && !l.Assistant && hasDiscoveredAgyWrapperEnv(l.Name) {
				out[i].Assistant = true
			}
		}
	}
	return out
}

// pathWrapperOf: shell is a wrapper script found on PATH (pathlaunchers.go) for the same agent as the runtime's launcher
// of that name. The runtime was told that name (a companion's --launcher), while the script was only discovered: the
// hub lists a discovered launcher only once it is allowed in Settings, so letting the script keep the name would
// leave neither in the list, and a conversation on the runtime's launcher could no longer send (#25149). The
// script still runs from a terminal as before.
func pathWrapperOf(shell, runtime proto.Launcher) bool {
	return shell.Source == "path" && shell.Agent != "" && shell.Agent == runtime.Agent
}

// shellLauncherNames are explicit shell launchers, excluding discovered CLI fallbacks that connected runtimes may
// own (none before the first list; nothing is run to get them).
func shellLauncherNames() map[string]bool {
	launcherCache.Lock()
	defer launcherCache.Unlock()
	names := make(map[string]bool, len(launcherCache.list))
	for _, l := range launcherCache.list {
		if !l.RuntimeFallback {
			names[l.Name] = true
		}
	}
	return names
}

// hello records h's runtime.hello unless another process holds the same runtime id. A ready connection with that id
// and another instance is a second process configured alike: refused with runtime_conflict (one of them needs another
// id). One with the same instance is this process's earlier connection — it reconnected before the node saw the old
// socket close — returned as stale for the caller to close. A runtime that sends no instance (an older SDK) is let in
// as before: the newest connection answers for the id.
//
// The ids in daemons.json (reserved) are the daemons' (daemons.go): a runtime on the socket may not take one, and a
// daemon whose id a runtime on the socket already has stays out until that one leaves (it is dialed again). A daemon's
// link says hello with the config's id and an instance of its own, so its next connection is its own again.
func (b *runtimeRegistry) hello(h *runtimeConn, hello runtimeHello, reserved func(string) bool, preempt func(o *runtimeConn, hello runtimeHello) bool) (stale []*runtimeConn, err error) {
	stale, _, err = b.registerHello(h, hello, reserved, preempt)
	return stale, err
}

func (b *runtimeRegistry) registerHello(h *runtimeConn, hello runtimeHello, reserved func(string) bool, preempt func(o *runtimeConn, hello runtimeHello) bool) (stale []*runtimeConn, replacedSessions []string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	daemon := h.daemon
	h.mu.Unlock()
	switch {
	case daemon != "" && hello.Runtime != daemon:
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("daemon %s said hello as %q", daemon, hello.Runtime)}
	case daemon == "" && reserved != nil && reserved(hello.Runtime):
		return nil, nil, &rpc.Error{Code: "runtime_conflict",
			Message: fmt.Sprintf("runtime id %q is reserved by a daemon in daemons.json; give this runtime another id", hello.Runtime)}
	}
	prevInstance := b.lastInstance[hello.Runtime]
	for _, o := range b.conns {
		if o == h {
			continue
		}
		o.mu.Lock()
		same := o.ready && o.hello.Runtime == hello.Runtime
		instance := o.hello.Instance
		onSocket := o.daemon == ""
		o.mu.Unlock()
		if !same {
			continue
		}
		if daemon != "" && onSocket {
			return nil, nil, &rpc.Error{Code: "runtime_conflict",
				Message: fmt.Sprintf("runtime id %q is in use by a runtime on this machine's socket", hello.Runtime)}
		}
		if preempt != nil && preempt(o, hello) {
			if instance != "" {
				prevInstance = instance
			}
			stale = append(stale, o)
			continue
		}
		if instance == "" || hello.Instance == "" {
			continue
		}
		if instance != hello.Instance {
			return nil, nil, &rpc.Error{Code: "runtime_conflict",
				Message: fmt.Sprintf("another process is connected to this node as runtime %q", hello.Runtime)}
		}
		stale = append(stale, o)
	}
	if prevInstance != "" && hello.Instance != "" && prevInstance != hello.Instance {
		drop := map[string]struct{}{}
		for _, o := range stale {
			for sid, owner := range b.owner {
				if owner == o {
					drop[sid] = struct{}{}
				}
			}
		}
		for sid, k := range b.known {
			if k.runtime == hello.Runtime {
				if owner := b.owner[sid]; owner == nil || slices.Contains(stale, owner) {
					drop[sid] = struct{}{}
				}
			}
		}
		if len(drop) > 0 {
			replacedSessions = make([]string, 0, len(drop))
			for sid := range drop {
				replacedSessions = append(replacedSessions, sid)
			}
		}
	}
	for _, o := range stale {
		o.superseded = true
		b.drainConnWorkersLocked(o)
	}
	if hello.Instance != "" {
		if b.lastInstance == nil {
			b.lastInstance = map[string]string{}
		}
		b.lastInstance[hello.Runtime] = hello.Instance
	}
	b.drainConnWorkersLocked(h)
	h.mu.Lock()
	h.hello, h.ready = hello, true
	h.mu.Unlock()
	return stale, replacedSessions, nil
}

func (b *runtimeRegistry) activeInstance(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.byRuntime(id)
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	inst := h.hello.Instance
	h.mu.Unlock()
	return inst, true
}

func (b *runtimeRegistry) unownedSessions(sessions []string) []string {
	if len(sessions) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(sessions))
	for _, sid := range sessions {
		if sid != "" && b.owner[sid] == nil {
			out = append(out, sid)
		}
	}
	return out
}

// startedHere: a row of a session the runtime has, not one it lists only while it is starting it or after that start
// failed (#8130). Only the former is remembered as the runtime's (remember): a Claude session whose takeover failed is
// this machine's own again once its row leaves the list, so its next message takes it over again and its pages are
// its transcript's, rather than everything going on to a runtime that has no such session.
func startedHere(s proto.Session) bool {
	return !s.Starting && s.StartError == ""
}

// markRemoteLocked latches id (or its parent for a subagent) as having belonged to a remote assistant runtime.
// Callers hold b.mu.
func (b *runtimeRegistry) markRemoteLocked(id string) {
	if id == "" {
		return
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	if b.remoteSessions == nil {
		b.remoteSessions = map[string]struct{}{}
	}
	b.remoteSessions[id] = struct{}{}
	if k, ok := b.known[id]; ok {
		k.remoteAgent = true
		b.known[id] = k
	}
}

func (b *runtimeRegistry) markRemote(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	b.markRemoteLocked(id)
	b.mu.Unlock()
}

// remember records that id belongs to h's runtime. Callers hold b.mu and h.mu.
func (b *runtimeRegistry) remember(h *runtimeConn, id string, now time.Time) {
	label := h.hello.Name
	if label == "" {
		label = h.hello.Runtime
	}
	isRemote := b.known[id].remoteAgent || (h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent)
	if _, latched := b.remoteSessions[id]; latched {
		isRemote = true
	}
	if isRemote {
		b.markRemoteLocked(id)
	}
	b.known[id] = knownSession{runtime: h.hello.Runtime, label: label, remoteAgent: isRemote, at: now}
	delete(b.unclaimed, id)
	if len(b.known) > maxKnown {
		oldest := make([]string, 0, len(b.known))
		for k := range b.known {
			oldest = append(oldest, k)
		}
		sort.Slice(oldest, func(i, j int) bool { return b.known[oldest[i]].at.Before(b.known[oldest[j]].at) })
		for _, k := range oldest[:len(oldest)-maxKnown*3/4] {
			delete(b.known, k)
			if compact := b.compactions[k]; compact != nil && compact.state.State != proto.CompactionRunning {
				delete(b.compactions, k)
			}
		}
	}
}

// byRuntime is the newest ready connection of the runtime with this id, nil when it is not connected. Callers hold b.mu.
func (b *runtimeRegistry) byRuntime(rt string) *runtimeConn {
	var best *runtimeConn
	for _, h := range b.conns {
		h.mu.Lock()
		ok := h.ready && h.hello.Runtime == rt
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	return best
}

// connected: a runtime that said hello as rt is connected now.
func (b *runtimeRegistry) connected(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byRuntime(rt) != nil
}

// belongs is the runtime a session belongs to: the connection listing it, else the connected runtime that listed it
// before; known: it belongs to a runtime (connected or not), with that runtime's name. A subagent of a runtime's
// session ("<parent>@<child>", splitRuntimeChild) belongs to the parent's runtime, which answers for it.
//
// A session its runtime no longer lists and names as one of its Claude transcripts instead (unlisted_transcripts: an
// agent archived in Paseo, runtimeunlisted.go) is no longer the runtime's to answer for, whatever it listed before:
// it is a Claude session not running, read from its transcript, which a message has the machine's engine take over
// (continueInRuntime). Sent to the runtime, every call about it was refused until the node restarted and forgot it.
func (b *runtimeRegistry) belongs(id string) (h *runtimeConn, label string, known bool) {
	if b == nil || id == "" {
		return nil, "", false
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if o := b.owner[id]; o != nil {
		return o, "", true
	}
	k, ok := b.known[id]
	if !ok || b.namesUnlisted(k.runtime, id) {
		return nil, "", false
	}
	return b.byRuntime(k.runtime), k.label, true
}

// owns: the session's calls and pushes are h's (it lists the session, or listed or claimed it before).
func (b *runtimeRegistry) owns(h *runtimeConn, id string) bool {
	got, _, _ := b.belongs(id)
	return got != nil && got == h
}

// isRemoteSession reports whether id (or any listing/claimed metadata for it) has been associated with a remote
// assistant runtime, failing closed on ambiguous ownership across multiple connections.
func (b *runtimeRegistry) isRemoteSession(id string) bool {
	if b == nil || id == "" {
		return false
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.remoteSessions[id]; ok {
		return true
	}
	if k, ok := b.known[id]; ok && k.remoteAgent {
		return true
	}
	if o := b.owner[id]; o != nil && o.remoteAgent() {
		return true
	}
	for _, h := range b.conns {
		h.mu.Lock()
		isRemoteConn := h.ready && h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
		hasRow := false
		if isRemoteConn {
			for _, s := range h.sessions {
				if s.SessionID == id {
					hasRow = true
					break
				}
			}
		}
		h.mu.Unlock()
		if hasRow {
			return true
		}
	}
	if k, ok := b.known[id]; ok && !b.namesUnlisted(k.runtime, id) {
		if h := b.byRuntime(k.runtime); h != nil && h.remoteAgent() {
			return true
		}
	}
	return false
}

// claim records that h has the session (it answered for it).
func (b *runtimeRegistry) claim(h *runtimeConn, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	b.remember(h, id, time.Now())
	h.mu.Unlock()
}

// askable are the connections to ask about a session nobody claimed yet, newest first; none while the id was asked
// about lately.
func (b *runtimeRegistry) askable(id string) []*runtimeConn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if u, ok := b.unclaimed[id]; ok && time.Now().Before(u.until) {
		return nil
	}
	var out []*runtimeConn
	for _, h := range b.conns {
		h.mu.Lock()
		if h.ready {
			out = append(out, h)
		}
		h.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].serial > out[j].serial })
	return out
}

// unclaim: no runtime had the session; it is not asked about again for a minute. gone: the not-found of the runtime
// whose own id it is, given meanwhile for it (goneOf); nil when none said so.
func (b *runtimeRegistry) unclaim(id string, gone error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, u := range b.unclaimed {
		if time.Now().After(u.until) {
			delete(b.unclaimed, k)
		}
	}
	b.unclaimed[id] = unclaimedID{until: time.Now().Add(time.Minute), gone: gone}
}

// goneOf is the not-found the runtime whose own id it is gave for session id when it was asked lately (unclaim); nil
// when none did, or longer ago than a minute.
func (b *runtimeRegistry) goneOf(id string) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if u, ok := b.unclaimed[id]; ok && u.gone != nil && time.Now().Before(u.until) {
		return u.gone
	}
	return nil
}

// ready are the connections that said hello.
func (b *runtimeRegistry) ready() []*runtimeConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*runtimeConn
	for _, h := range b.conns {
		h.mu.Lock()
		if h.ready {
			out = append(out, h)
		}
		h.mu.Unlock()
	}
	return out
}

// resetWatches forgets what the hub watched (another hub connection, or none, from now on). Runtimes are not asked to
// stop: an unwatch could reach one after the next hub has watched the session again, and what they push meanwhile is
// harmless (the hub drops items nobody subscribed to).
func (b *runtimeRegistry) resetWatches() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.watching = map[string]int{}
	b.lastHistory = map[string]string{}
	b.watchParents = map[string]context.Context{}
	b.live = nil
	for _, h := range b.conns {
		h.mu.Lock()
		h.watched = map[string]bool{}
		h.watchTokens = map[string]uint64{}
		h.mu.Unlock()
	}
}

// assistantIn is the connected runtime that runs assistant conversations (caps.assistant in its hello) whose process
// is one of pids, nil when none is.
func (b *runtimeRegistry) assistantIn(pids []int) *runtimeConn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		ok := h.ready && h.hello.Caps.Assistant && h.pid > 0 && slices.Contains(pids, h.pid)
		h.mu.Unlock()
		if ok {
			return h
		}
	}
	return nil
}

func cleanHostPIDs(pids []int) []int {
	if len(pids) == 0 {
		return nil
	}
	self := os.Getpid()
	out := make([]int, 0, min(len(pids), 16))
	for _, pid := range pids {
		if pid <= 1 || pid == self || slices.Contains(out, pid) {
			continue
		}
		out = append(out, pid)
		if len(out) >= 16 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (b *runtimeRegistry) setHostPIDs(h *runtimeConn, pids []int) {
	if b == nil || h == nil {
		return
	}
	cleaned := cleanHostPIDs(pids)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h {
		return
	}
	h.mu.Lock()
	if h.ready && h.daemon == "" {
		h.hostPIDs = cleaned
	}
	h.mu.Unlock()
}

// localIn is the connected local (non-daemon) runtime whose process (or verified sibling host PID)
// is a strict ancestor of pids[0], along with its index in pids, or (nil, -1) when none is.
// When more than one runtime appears in pids, the closest ancestor (smallest index > 0, then newest serial) wins.
func (b *runtimeRegistry) localIn(pids []int) (*runtimeConn, int) {
	if b == nil || len(pids) < 2 {
		return nil, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	bestIdx := -1
	consider := func(h *runtimeConn, rpid int) {
		if rpid <= 0 {
			return
		}
		if idx := slices.Index(pids, rpid); idx > 0 && (bestIdx < 0 || idx < bestIdx || (idx == bestIdx && h.serial > best.serial)) {
			best, bestIdx = h, idx
		}
	}
	for _, h := range b.conns {
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		ok := h.ready && h.daemon == ""
		rpid := h.pid
		hosts := slices.Clone(h.hostPIDs)
		h.mu.Unlock()
		if !ok {
			continue
		}
		consider(h, rpid)
		for _, hp := range hosts {
			consider(h, hp)
		}
	}
	return best, bestIdx
}

// localAgyDesktopIn matches a connected local Antigravity Desktop runtime against externally discovered
// desktop host PIDs (hub_<port>.json) when the companion has not explicitly reported runtime.host_pids.
func (b *runtimeRegistry) localAgyDesktopIn(pids, hostPIDs []int) (*runtimeConn, int) {
	if b == nil || len(pids) < 2 || len(hostPIDs) == 0 {
		return nil, -1
	}
	bestIdx := -1
	for _, hp := range hostPIDs {
		if hp <= 1 {
			continue
		}
		if idx := slices.Index(pids, hp); idx > 0 && (bestIdx < 0 || idx < bestIdx) {
			bestIdx = idx
		}
	}
	if bestIdx < 0 {
		return nil, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	for _, h := range b.conns {
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		ok := h.ready && h.daemon == "" && (h.hello.Runtime == agyDesktopRuntimeID || h.hello.Agent == agyDesktopRuntimeID)
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	if best == nil {
		return nil, -1
	}
	return best, bestIdx
}

// uniqueSessionWithSuffix returns the single session owned by h whose ID ends with suffix,
// or "" if none or more than one matches.
func (b *runtimeRegistry) uniqueSessionWithSuffix(h *runtimeConn, suffix string) string {
	if b == nil || h == nil || suffix == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	found := ""
	consider := func(id string) bool {
		if !strings.HasSuffix(id, suffix) {
			return true
		}
		if found != "" && found != id {
			found = ""
			return false
		}
		found = id
		return true
	}
	for id, owner := range b.owner {
		if owner == h && !consider(id) {
			return ""
		}
	}
	h.mu.Lock()
	rt := h.hello.Runtime
	h.mu.Unlock()
	if rt != "" && b.byRuntime(rt) == h {
		for id, k := range b.known {
			if k.runtime == rt && b.owner[id] == nil && !b.namesUnlisted(rt, id) {
				if !consider(id) {
					return ""
				}
			}
		}
	}
	return found
}

func (b *runtimeRegistry) clearAssistantPIDs() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		h.mu.Lock()
		for id, wpid := range h.assistantPIDs {
			attested := h.attestedPIDs[id].pid == wpid
			procID := h.assistantProcIDs[id]
			if attested && h.attestedPIDs[id].procID.Start != "" {
				procID = h.attestedPIDs[id].procID
			}
			b.recordClosedWorkerLocked(h.pid, h.procID, id, wpid, procID, false, attested)
		}
		h.assistantPIDs = nil
		h.assistantProcIDs = nil
		h.mu.Unlock()
	}
}

func (b *runtimeRegistry) setAssistantPIDs(h *runtimeConn, reports map[string]int, isAssistant func(string) bool) {
	h.mu.Lock()
	pid := h.pid
	ready := h.ready && h.hello.Caps.Assistant
	h.mu.Unlock()
	if !ready || pid <= 0 {
		return
	}
	verified := make(map[string]int)
	verifiedProcIDs := make(map[string]osproc.ProcIdentity)
	counts := make(map[int]int)
	// A process reported for two sessions is shared, even when one of those
	// sessions is an ordinary Agent. Never grant it assistant authority.
	for _, worker := range reports {
		counts[worker]++
	}
	for id, worker := range reports {
		if counts[worker] == 1 && runtimeSessionID(id) && strictDescendant(worker, pid, parentPID) && isAssistant(id) {
			verified[id] = worker
			verifiedProcIDs[id] = osproc.Identify(worker)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return
	}
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return
		default:
		}
	}
	otherPIDs := b.otherConnWorkerPIDsLocked(h)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready && h.hello.Caps.Assistant && h.pid == pid {
		// Protect synchronously attested workers against racing runtime.assistant_pids snapshots and never let a
		// later snapshot reassign an attested worker PID to another session. Drop an attested entry once it is
		// omitted or replaced by a different reported PID and its original OS process instance is gone/no longer a
		// descendant of this runtime (including OS PID reuse detection via osproc.ProcIdentity).
		attestedByPID := make(map[int]string, len(h.attestedPIDs))
		for id, entry := range h.attestedPIDs {
			alive := (entry.procID.Start != "" && entry.procID.StillIs(entry.pid)) ||
				(entry.procID.Start == "" && strictDescendant(entry.pid, pid, parentPID))
			reported, listed := reports[id]
			if (!listed || reported != entry.pid) && !alive {
				delete(h.attestedPIDs, id)
				continue
			}
			attestedByPID[entry.pid] = id
		}
		for wpid, entry := range b.closedWorkers {
			if !closedWorkerAlive(wpid, entry, parentPID) {
				delete(b.closedWorkers, wpid)
			}
		}
		for id, wpid := range h.assistantPIDs {
			if wpid <= 0 {
				continue
			}
			procID := h.assistantProcIDs[id]
			alive := (procID.Start != "" && procID.StillIs(wpid)) ||
				(procID.Start == "" && strictDescendant(wpid, pid, parentPID))
			if alive {
				if _, taken := attestedByPID[wpid]; !taken {
					attestedByPID[wpid] = id
				}
			}
		}
		for id, worker := range verified {
			if _, taken := otherPIDs[worker]; taken {
				delete(verified, id)
				delete(verifiedProcIDs, id)
				continue
			}
			if owner, taken := attestedByPID[worker]; taken && owner != id {
				delete(verified, id)
				delete(verifiedProcIDs, id)
				continue
			}
			if closed, wasClosed := b.closedWorkers[worker]; wasClosed {
				if cur, hasAttested := h.attestedPIDs[id]; hasAttested && cur.pid > 0 && cur.pid != worker {
					delete(verified, id)
					delete(verifiedProcIDs, id)
					continue
				}
				if closed.revoked || closed.session != id || !closedWorkerSameRuntime(closed, pid, h.procID) {
					delete(verified, id)
					delete(verifiedProcIDs, id)
					continue
				}
				delete(b.closedWorkers, worker)
				if closed.procID.Start != "" {
					verifiedProcIDs[id] = closed.procID
				}
				if closed.attested {
					if h.attestedPIDs == nil {
						h.attestedPIDs = map[string]attestedWorker{}
					}
					h.attestedPIDs[id] = attestedWorker{pid: worker, procID: verifiedProcIDs[id]}
				}
			}
		}
		for id, wpid := range h.assistantPIDs {
			if wpid > 0 && verified[id] != wpid {
				attested := h.attestedPIDs[id].pid == wpid
				procID := h.assistantProcIDs[id]
				if attested && h.attestedPIDs[id].procID.Start != "" {
					procID = h.attestedPIDs[id].procID
				}
				b.recordClosedWorkerLocked(pid, h.procID, id, wpid, procID, false, attested)
			}
		}
		h.assistantPIDs = verified
		h.assistantProcIDs = verifiedProcIDs
	}
}

func (b *runtimeRegistry) nowOriginLocked() time.Time {
	if b != nil && b.originNow != nil {
		return b.originNow()
	}
	return time.Now()
}

func (b *runtimeRegistry) originTTLLocked() time.Duration {
	if b != nil && b.originStartTTL > 0 {
		return b.originStartTTL
	}
	return defaultOriginStartTTL
}

func (b *runtimeRegistry) originQueueTTLLocked() time.Duration {
	if b != nil && b.originQueuedTTL > 0 {
		return b.originQueuedTTL
	}
	return defaultOriginQueuedTTL
}

func (b *runtimeRegistry) pruneExpiredOriginStartsLocked(now time.Time) {
	for tok, rec := range b.originStarts {
		if rec == nil || (!rec.expiresAt.IsZero() && !now.Before(rec.expiresAt)) {
			delete(b.originStarts, tok)
		}
	}
}

func (b *runtimeRegistry) pruneIdleOriginEpochsLocked() {
	if len(b.originEpoch) <= maxOriginEpochs {
		return
	}
	active := make(map[string]struct{}, len(b.originStarts)+len(b.guestStarts)+len(b.owner))
	for _, rec := range b.originStarts {
		if rec != nil && rec.expectedSessionID != "" {
			active[rec.expectedSessionID] = struct{}{}
		}
	}
	for _, rec := range b.guestStarts {
		if rec != nil && rec.expectedSessionID != "" {
			active[rec.expectedSessionID] = struct{}{}
		}
	}
	for sid := range b.owner {
		active[sid] = struct{}{}
	}
	for len(b.originEpoch) > maxOriginEpochs {
		var oldestID string
		var oldestEpoch uint64
		for sid, ep := range b.originEpoch {
			if _, keep := active[sid]; keep {
				continue
			}
			if oldestID == "" || ep < oldestEpoch {
				oldestID = sid
				oldestEpoch = ep
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.originEpoch, oldestID)
	}
}

func runtimeConnIdentity(h *runtimeConn) (rtID string, pid int, procID osproc.ProcIdentity) {
	if h == nil {
		return "", 0, osproc.ProcIdentity{}
	}
	h.mu.Lock()
	rtID, pid, procID = h.hello.Runtime, h.pid, h.procID
	h.mu.Unlock()
	return rtID, pid, procID
}

func runtimeConnMatchesIdentity(c, target *runtimeConn, rtID string, pid int, procID osproc.ProcIdentity) bool {
	if target == nil || c == target {
		return true
	}
	if c == nil {
		return false
	}
	c.mu.Lock()
	cID, cPID, cProcID := c.hello.Runtime, c.pid, c.procID
	c.mu.Unlock()
	if rtID != "" && cID == rtID {
		return true
	}
	return pid > 0 && closedWorkerSameRuntime(closedAssistantWorker{runtimePID: pid, runtimeProcID: procID}, cPID, cProcID)
}

func (b *runtimeRegistry) revokeOriginStartsForSessionLocked(h *runtimeConn, sessionID string) {
	if sessionID == "" {
		return
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	for tok, rec := range b.originStarts {
		if rec != nil && rec.expectedSessionID == sessionID && (h == nil || runtimeConnMatchesIdentity(rec.host, h, hID, hPID, hProcID)) {
			delete(b.originStarts, tok)
		}
	}
	if b.originEpoch == nil {
		b.originEpoch = map[string]uint64{}
	}
	b.originRevokeSeq++
	b.originEpoch[sessionID] = b.originRevokeSeq
	b.pruneIdleOriginEpochsLocked()
}

func (b *runtimeRegistry) revokeOriginStartsForSession(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
}

func (b *runtimeRegistry) originEpochMatches(sessionID string, epoch uint64) bool {
	if b == nil || sessionID == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.originEpoch[sessionID] == epoch
}

func (b *runtimeRegistry) beginOriginStart(h *runtimeConn, token, origin, launcher, cwd, expectedSessionID string) *pendingOriginStart {
	return b.beginOriginStartWithOptions(h, token, origin, launcher, cwd, expectedSessionID, false)
}

func (b *runtimeRegistry) beginOriginStartTransition(h *runtimeConn, token, origin, launcher, cwd, expectedSessionID string) *pendingOriginStart {
	return b.beginOriginStartWithOptions(h, token, origin, launcher, cwd, expectedSessionID, true)
}

func (b *runtimeRegistry) beginOriginStartWithOptions(h *runtimeConn, token, origin, launcher, cwd, expectedSessionID string, allowTransition bool) *pendingOriginStart {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowOriginLocked()
	if b.originStarts == nil {
		b.originStarts = map[string]*pendingOriginStart{}
	} else {
		b.pruneExpiredOriginStartsLocked(now)
	}
	if _, exists := b.originStarts[token]; !exists {
		for len(b.originStarts) >= maxPendingOriginStarts {
			var oldestTok string
			var oldestAt time.Time
			for k, v := range b.originStarts {
				if v == nil || oldestTok == "" || v.expiresAt.Before(oldestAt) {
					oldestTok = k
					if v != nil {
						oldestAt = v.expiresAt
					} else {
						oldestAt = time.Time{}
					}
				}
			}
			if oldestTok == "" {
				break
			}
			delete(b.originStarts, oldestTok)
		}
	}
	var epoch uint64
	if expectedSessionID != "" {
		epoch = b.originEpoch[expectedSessionID]
	}
	rec := &pendingOriginStart{
		host:              h,
		token:             token,
		origin:            origin,
		launcher:          launcher,
		cwd:               cwd,
		expectedSessionID: expectedSessionID,
		allowTransition:   allowTransition,
		epoch:             epoch,
		expiresAt:         now.Add(b.originTTLLocked()),
	}
	b.originStarts[token] = rec
	return rec
}

func (b *runtimeRegistry) endOriginStart(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec := b.originStarts[token]; rec != nil && rec.attestedSessionID == "" {
		rec.aborted = true
	}
	delete(b.originStarts, token)
}

func (b *runtimeRegistry) abortOriginStart(rec *pendingOriginStart) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.originStarts, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

func (b *runtimeRegistry) abortOriginStartIfUnattested(rec *pendingOriginStart) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.originStarts, rec.token)
	if rec.consumed && rec.attestedSessionID != "" {
		return rec.attestedSessionID, true
	}
	rec.aborted = true
	return "", false
}

// releaseOriginStartForCall either immediately removes token (when consumed, unbound, transitioning origin,
// completed without queueing, or definitively rejected) or keeps an unconsumed session-bound token valid
// through a bounded TTL when an already-inbox session.send is queued behind an active turn or its caller
// timed out while a non-cancelled cold start is still finishing attestation.
func (b *runtimeRegistry) releaseOriginStartForCall(token string, queued bool, err error) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	rec := b.originStarts[token]
	b.mu.Unlock()
	b.releaseOriginStartRecForCall(rec, queued, err)
}

func (b *runtimeRegistry) releaseOriginStartRecForCall(rec *pendingOriginStart, queued bool, err error) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec.expectedSessionID != "" && !rec.allowTransition {
		var keepTTL time.Duration
		switch {
		case err == nil && queued:
			keepTTL = b.originQueueTTLLocked()
		case errors.Is(err, context.DeadlineExceeded):
			keepTTL = b.originTTLLocked()
		}
		if keepTTL > 0 {
			if !rec.consumed && b.originStarts[rec.token] == rec {
				rec.expiresAt = b.nowOriginLocked().Add(keepTTL)
			}
			return
		}
	}
	delete(b.originStarts, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

func (b *runtimeRegistry) consumeOriginStart(h *runtimeConn, token, origin, sessionID string) (*pendingOriginStart, error) {
	if b == nil || h == nil || token == "" {
		return nil, fmt.Errorf("invalid origin_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowOriginLocked()
	rec := b.originStarts[token]
	if rec == nil || rec.host != h || rec.consumed {
		return nil, fmt.Errorf("invalid or expired origin_token")
	}
	if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
		delete(b.originStarts, token)
		return nil, fmt.Errorf("invalid or expired origin_token")
	}
	if rec.origin != origin {
		return nil, fmt.Errorf("origin mismatch")
	}
	if rec.expectedSessionID != "" && rec.expectedSessionID != sessionID {
		return nil, fmt.Errorf("session_id mismatch")
	}
	rec.consumed = true
	delete(b.originStarts, token)
	return rec, nil
}

func (b *runtimeRegistry) recordOriginAttested(rec *pendingOriginStart, sessionID string) bool {
	if b == nil || rec == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec.aborted {
		return false
	}
	rec.attestedSessionID = sessionID
	return true
}

func (b *runtimeRegistry) attestedSessionOf(rec *pendingOriginStart) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return rec.attestedSessionID, rec.consumed && rec.attestedSessionID != ""
}

// canonicalGuestTools trims, drops empty entries, sorts, and deduplicates guest tool allowlists so node
// attestation matches the companion's normalized policy regardless of caller ordering.
func canonicalGuestTools(tools []string) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if s := strings.TrimSpace(tool); s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (b *runtimeRegistry) pruneExpiredGuestStartsLocked(now time.Time) {
	for tok, rec := range b.guestStarts {
		if rec == nil || (!rec.expiresAt.IsZero() && !now.Before(rec.expiresAt)) {
			delete(b.guestStarts, tok)
		}
	}
}

func (b *runtimeRegistry) revokeGuestStartsForSessionLocked(h *runtimeConn, sessionID string) {
	if sessionID == "" {
		return
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	for tok, rec := range b.guestStarts {
		if rec != nil && rec.expectedSessionID == sessionID && (h == nil || runtimeConnMatchesIdentity(rec.host, h, hID, hPID, hProcID)) {
			delete(b.guestStarts, tok)
		}
	}
	if b.originEpoch == nil {
		b.originEpoch = map[string]uint64{}
	}
	b.originRevokeSeq++
	b.originEpoch[sessionID] = b.originRevokeSeq
	b.pruneIdleOriginEpochsLocked()
}

func (b *runtimeRegistry) revokeGuestStartsForSession(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeGuestStartsForSessionLocked(h, sessionID)
}

func (b *runtimeRegistry) beginGuestStart(h *runtimeConn, token, kind string, tools []string, launcher, cwd, roomSessionID, expectedSessionID string) *pendingGuestStart {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowOriginLocked()
	if b.guestStarts == nil {
		b.guestStarts = map[string]*pendingGuestStart{}
	} else {
		b.pruneExpiredGuestStartsLocked(now)
	}
	if _, exists := b.guestStarts[token]; !exists {
		for len(b.guestStarts) >= maxPendingOriginStarts {
			var oldestTok string
			var oldestAt time.Time
			for k, v := range b.guestStarts {
				if v == nil || oldestTok == "" || v.expiresAt.Before(oldestAt) {
					oldestTok = k
					if v != nil {
						oldestAt = v.expiresAt
					} else {
						oldestAt = time.Time{}
					}
				}
			}
			if oldestTok == "" {
				break
			}
			delete(b.guestStarts, oldestTok)
		}
	}
	var epoch uint64
	if expectedSessionID != "" {
		epoch = b.originEpoch[expectedSessionID]
	}
	rec := &pendingGuestStart{
		host:              h,
		token:             token,
		kind:              strings.TrimSpace(kind),
		tools:             canonicalGuestTools(tools),
		launcher:          launcher,
		cwd:               cwd,
		roomSessionID:     roomSessionID,
		expectedSessionID: expectedSessionID,
		epoch:             epoch,
		expiresAt:         now.Add(b.originTTLLocked()),
	}
	b.guestStarts[token] = rec
	return rec
}

func (b *runtimeRegistry) endGuestStart(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec := b.guestStarts[token]; rec != nil && rec.attestedSessionID == "" {
		rec.aborted = true
	}
	delete(b.guestStarts, token)
}

func (b *runtimeRegistry) abortGuestStart(rec *pendingGuestStart) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.guestStarts, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

func (b *runtimeRegistry) abortGuestStartIfUnattested(rec *pendingGuestStart) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.guestStarts, rec.token)
	if rec.consumed && rec.attestedSessionID != "" {
		return rec.attestedSessionID, true
	}
	rec.aborted = true
	return "", false
}

// releaseGuestStartForCall mirrors releaseOriginStartForCall: it deletes token immediately unless an unconsumed,
// session-bound guest session.send was queued behind an active turn or its caller timed out while attestation is
// still in flight, in which case it bounds the token with a finite TTL.
func (b *runtimeRegistry) releaseGuestStartForCall(token string, queued bool, err error) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	rec := b.guestStarts[token]
	b.mu.Unlock()
	b.releaseGuestStartRecForCall(rec, queued, err)
}

func (b *runtimeRegistry) releaseGuestStartRecForCall(rec *pendingGuestStart, queued bool, err error) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec.expectedSessionID != "" {
		var keepTTL time.Duration
		switch {
		case err == nil && queued:
			keepTTL = b.originQueueTTLLocked()
		case errors.Is(err, context.DeadlineExceeded):
			keepTTL = b.originTTLLocked()
		}
		if keepTTL > 0 {
			if !rec.consumed && b.guestStarts[rec.token] == rec {
				rec.expiresAt = b.nowOriginLocked().Add(keepTTL)
			}
			return
		}
	}
	delete(b.guestStarts, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

func (b *runtimeRegistry) consumeGuestStart(h *runtimeConn, token, kind string, tools []string, sessionID string) (*pendingGuestStart, error) {
	if b == nil || h == nil || token == "" {
		return nil, fmt.Errorf("invalid guest_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowOriginLocked()
	rec := b.guestStarts[token]
	if rec == nil || rec.host != h || rec.consumed {
		return nil, fmt.Errorf("invalid or expired guest_token")
	}
	if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
		delete(b.guestStarts, token)
		return nil, fmt.Errorf("invalid or expired guest_token")
	}
	if rec.kind != kind {
		return nil, fmt.Errorf("guest kind mismatch")
	}
	for _, t := range tools {
		if strings.TrimSpace(t) != t {
			return nil, fmt.Errorf("guest tools mismatch")
		}
	}
	canonTools := canonicalGuestTools(tools)
	if len(rec.tools) == 0 || len(canonTools) == 0 || len(canonTools) != len(tools) || !slices.Equal(rec.tools, canonTools) {
		return nil, fmt.Errorf("guest tools mismatch")
	}
	if rec.expectedSessionID != "" && rec.expectedSessionID != sessionID {
		return nil, fmt.Errorf("session_id mismatch")
	}
	rec.consumed = true
	delete(b.guestStarts, token)
	return rec, nil
}

func (b *runtimeRegistry) recordGuestAttested(rec *pendingGuestStart, sessionID string) bool {
	if b == nil || rec == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec.aborted {
		return false
	}
	rec.attestedSessionID = sessionID
	return true
}

func (b *runtimeRegistry) attestedGuestSessionOf(rec *pendingGuestStart) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return rec.attestedSessionID, rec.consumed && rec.attestedSessionID != ""
}

// bindAttestedAssistantWorker synchronously binds a session's verified worker PID (with OS process identity to
// defeat PID reuse) on h and claims ownership of sessionID before the companion loads MCP servers, closing the
// pre-tool startup window. When requireFresh is true, ownership/known-session conflicts are rejected atomically under b.mu.
func (b *runtimeRegistry) bindAttestedAssistantWorker(h *runtimeConn, sessionID string, workerPID int, requireFresh bool) error {
	return b.bindAttestedAssistantWorkerWithEpoch(h, sessionID, workerPID, requireFresh, false, 0)
}

func (b *runtimeRegistry) bindAttestedAssistantWorkerWithEpoch(h *runtimeConn, sessionID string, workerPID int, requireFresh, checkEpoch bool, expectedEpoch uint64) error {
	return b.bindAttestedAssistantWorkerChecked(h, sessionID, workerPID, requireFresh, checkEpoch, expectedEpoch, nil)
}

func (b *runtimeRegistry) bindAttestedAssistantWorkerChecked(h *runtimeConn, sessionID string, workerPID int, requireFresh, checkEpoch bool, expectedEpoch uint64, aborted *bool) error {
	if b == nil || h == nil || !runtimeSessionID(sessionID) || workerPID <= 0 {
		return fmt.Errorf("invalid worker binding")
	}
	procID := osproc.Identify(workerPID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return fmt.Errorf("runtime connection closed")
	}
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return fmt.Errorf("runtime connection closed")
		default:
		}
	}
	if aborted != nil && *aborted {
		return errOriginTokenRevoked
	}
	if checkEpoch && b.originEpoch[sessionID] != expectedEpoch {
		return errOriginTokenRevoked
	}
	if requireFresh {
		if _, owned := b.owner[sessionID]; owned {
			return errAttestedSessionConflict
		}
		if _, known := b.known[sessionID]; known {
			return errAttestedSessionConflict
		}
	}
	otherPIDs := b.otherConnWorkerPIDsLocked(h)
	if owner, taken := otherPIDs[workerPID]; taken {
		return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, owner)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || !h.hello.Caps.Assistant {
		return fmt.Errorf("runtime is not an assistant host")
	}
	for other, entry := range h.attestedPIDs {
		if other != sessionID && entry.pid == workerPID {
			if entry.procID.Start != "" && !entry.procID.StillIs(entry.pid) {
				delete(h.attestedPIDs, other)
				if h.assistantPIDs[other] == entry.pid {
					delete(h.assistantPIDs, other)
					delete(h.assistantProcIDs, other)
				}
				continue
			}
			return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, other)
		}
	}
	for other, pid := range h.assistantPIDs {
		if other != sessionID && pid == workerPID {
			if procID := h.assistantProcIDs[other]; procID.Start != "" && !procID.StillIs(pid) {
				delete(h.assistantPIDs, other)
				delete(h.assistantProcIDs, other)
				continue
			}
			return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, other)
		}
	}
	if closed, ok := b.closedWorkers[workerPID]; ok {
		if !closedWorkerAlive(workerPID, closed, parentPID) {
			delete(b.closedWorkers, workerPID)
		} else if closed.revoked || closed.session != sessionID || !closedWorkerSameRuntime(closed, h.pid, h.procID) {
			return fmt.Errorf("worker_pid %d belongs to closed session %s", workerPID, closed.session)
		} else {
			delete(b.closedWorkers, workerPID)
		}
	}
	if prev, ok := h.attestedPIDs[sessionID]; ok && prev.pid > 0 && prev.pid != workerPID {
		b.recordClosedWorkerLocked(h.pid, h.procID, sessionID, prev.pid, prev.procID, true, true)
	}
	if prevPID, ok := h.assistantPIDs[sessionID]; ok && prevPID > 0 && prevPID != workerPID {
		attested := h.attestedPIDs[sessionID].pid == prevPID
		prevProcID := h.assistantProcIDs[sessionID]
		if attested && h.attestedPIDs[sessionID].procID.Start != "" {
			prevProcID = h.attestedPIDs[sessionID].procID
		}
		b.recordClosedWorkerLocked(h.pid, h.procID, sessionID, prevPID, prevProcID, true, attested)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && wpid != workerPID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
	if h.attestedPIDs == nil {
		h.attestedPIDs = map[string]attestedWorker{}
	}
	if h.assistantPIDs == nil {
		h.assistantPIDs = map[string]int{}
	}
	if h.assistantProcIDs == nil {
		h.assistantProcIDs = map[string]osproc.ProcIdentity{}
	}
	h.attestedPIDs[sessionID] = attestedWorker{pid: workerPID, procID: procID}
	h.assistantPIDs[sessionID] = workerPID
	h.assistantProcIDs[sessionID] = procID
	b.remember(h, sessionID, time.Now())
	return nil
}

// otherConnWorkerPIDsLocked returns worker PIDs currently owned by any connection other than exclude.
// Callers must hold b.mu and must not hold any runtimeConn.mu.
func (b *runtimeRegistry) otherConnWorkerPIDsLocked(exclude *runtimeConn) map[int]string {
	out := make(map[int]string)
	for _, o := range b.conns {
		if o == exclude {
			continue
		}
		o.mu.Lock()
		for id, entry := range o.attestedPIDs {
			if entry.pid > 0 && (entry.procID.Start == "" || entry.procID.StillIs(entry.pid)) {
				out[entry.pid] = id
			}
		}
		for id, wpid := range o.assistantPIDs {
			if wpid <= 0 {
				continue
			}
			if procID := o.assistantProcIDs[id]; procID.Start != "" && !procID.StillIs(wpid) {
				continue
			}
			if _, exists := out[wpid]; !exists {
				out[wpid] = id
			}
		}
		o.mu.Unlock()
	}
	return out
}

// drainConnWorkersLocked moves all attested and reported assistant worker PIDs on c into b.closedWorkers and clears
// c's active worker maps. Callers must hold b.mu and must not hold c.mu.
func (b *runtimeRegistry) drainConnWorkersLocked(c *runtimeConn) {
	if b == nil || c == nil {
		return
	}
	c.mu.Lock()
	for id, entry := range c.attestedPIDs {
		b.recordClosedWorkerLocked(c.pid, c.procID, id, entry.pid, entry.procID, false, true)
	}
	for id, wpid := range c.assistantPIDs {
		attested := c.attestedPIDs[id].pid == wpid
		procID := c.assistantProcIDs[id]
		if attested && c.attestedPIDs[id].procID.Start != "" {
			procID = c.attestedPIDs[id].procID
		}
		b.recordClosedWorkerLocked(c.pid, c.procID, id, wpid, procID, false, attested)
	}
	c.assistantPIDs = nil
	c.assistantProcIDs = nil
	c.attestedPIDs = nil
	c.mu.Unlock()
}

func (b *runtimeRegistry) drainWorkersToClosed(c *runtimeConn) {
	if b == nil || c == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.drainConnWorkersLocked(c)
}

// demoteAttestedWorker clears the attested inbox-worker binding after a session leaves origin:inbox, while preserving
// any newer ordinary worker PID already reported in h.assistantPIDs.
func (b *runtimeRegistry) demoteAttestedWorker(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
	demoteOne := func(c *runtimeConn) {
		c.mu.Lock()
		if prev, ok := c.attestedPIDs[sessionID]; ok {
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, prev.pid, prev.procID, true, true)
			delete(c.attestedPIDs, sessionID)
			if prev.pid > 0 && c.assistantPIDs[sessionID] == prev.pid {
				delete(c.assistantPIDs, sessionID)
				delete(c.assistantProcIDs, sessionID)
			}
		}
		c.mu.Unlock()
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	demotedH := false
	for _, c := range b.conns {
		if runtimeConnMatchesIdentity(c, h, hID, hPID, hProcID) {
			if c == h {
				demotedH = true
			}
			demoteOne(c)
		}
	}
	if h != nil && !demotedH {
		demoteOne(h)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
}

func closedWorkerAlive(wpid int, entry closedAssistantWorker, parent func(int) (int, error)) bool {
	if wpid <= 0 || entry.runtimePID <= 0 {
		return false
	}
	if entry.procID.Start != "" {
		return entry.procID.StillIs(wpid)
	}
	if entry.runtimeProcID.Start != "" && !entry.runtimeProcID.StillIs(entry.runtimePID) {
		return false
	}
	return strictDescendant(wpid, entry.runtimePID, parent)
}

func closedWorkerSameRuntime(entry closedAssistantWorker, runtimePID int, runtimeProcID osproc.ProcIdentity) bool {
	if entry.runtimePID <= 0 || entry.runtimePID != runtimePID {
		return false
	}
	return entry.runtimeProcID.Start == "" || runtimeProcID.Start == "" || entry.runtimeProcID == runtimeProcID
}

// recordClosedWorkerLocked records a still-alive worker PID in b.closedWorkers. Callers must hold b.mu.
// Existing live entries are never overwritten with a different session and revoked=true/attested=true are never downgraded.
func (b *runtimeRegistry) recordClosedWorkerLocked(runtimePID int, runtimeProcID osproc.ProcIdentity, sessionID string, wpid int, procID osproc.ProcIdentity, revoked, attested bool) {
	if b == nil || sessionID == "" || wpid <= 0 || runtimePID <= 0 {
		return
	}
	verifiedByProcID := procID.Start != "" && procID.StillIs(wpid)
	if !verifiedByProcID {
		if procID.Start != "" {
			return
		}
		if !strictDescendant(wpid, runtimePID, parentPID) {
			return
		}
		if runtimeProcID.Start != "" && !runtimeProcID.StillIs(runtimePID) {
			return
		}
		procID = osproc.Identify(wpid)
	}
	if prev, saved := b.closedWorkers[wpid]; saved && closedWorkerAlive(wpid, prev, parentPID) {
		changed := false
		if revoked && !prev.revoked {
			prev.revoked = true
			changed = true
		}
		if attested && !prev.attested {
			prev.attested = true
			changed = true
		}
		if procID.Start != "" && prev.procID.Start == "" {
			prev.procID = procID
			changed = true
		}
		if changed {
			b.closedWorkers[wpid] = prev
		}
		return
	}
	if runtimeProcID.Start == "" {
		runtimeProcID = osproc.Identify(runtimePID)
	}
	if b.closedWorkers == nil {
		b.closedWorkers = map[int]closedAssistantWorker{}
	}
	b.closedWorkers[wpid] = closedAssistantWorker{
		runtimePID:    runtimePID,
		runtimeProcID: runtimeProcID,
		session:       sessionID,
		procID:        procID,
		revoked:       revoked,
		attested:      attested,
	}
}

func (b *runtimeRegistry) clearAttestedWorker(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
	b.revokeGuestStartsForSessionLocked(h, sessionID)
	clearOne := func(c *runtimeConn) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if entry, ok := c.attestedPIDs[sessionID]; ok {
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, entry.pid, entry.procID, true, true)
		}
		if wpid, ok := c.assistantPIDs[sessionID]; ok {
			attested := c.attestedPIDs[sessionID].pid == wpid
			procID := c.assistantProcIDs[sessionID]
			if attested && c.attestedPIDs[sessionID].procID.Start != "" {
				procID = c.attestedPIDs[sessionID].procID
			}
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, wpid, procID, true, attested)
		}
		delete(c.attestedPIDs, sessionID)
		delete(c.assistantPIDs, sessionID)
		delete(c.assistantProcIDs, sessionID)
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	clearedH := false
	for _, c := range b.conns {
		if runtimeConnMatchesIdentity(c, h, hID, hPID, hProcID) {
			if c == h {
				clearedH = true
			}
			clearOne(c)
		}
	}
	if h != nil && !clearedH {
		clearOne(h)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
}

// clearAttestedWorkerPID removes a specific workerPID binding rolled back after a late TOCTOU rejection without
// disturbing a newer ordinary worker PID already reported for sessionID.
func (b *runtimeRegistry) clearAttestedWorkerPID(h *runtimeConn, sessionID string, workerPID int) {
	if b == nil || h == nil || sessionID == "" || workerPID <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hID, hPID, hProcID := runtimeConnIdentity(h)
	var procID osproc.ProcIdentity
	clearConnPID := func(c *runtimeConn) {
		c.mu.Lock()
		if entry, ok := c.attestedPIDs[sessionID]; ok && entry.pid == workerPID {
			if procID.Start == "" {
				procID = entry.procID
			}
			delete(c.attestedPIDs, sessionID)
		}
		if c.assistantPIDs[sessionID] == workerPID {
			if procID.Start == "" {
				procID = c.assistantProcIDs[sessionID]
			}
			delete(c.assistantPIDs, sessionID)
			delete(c.assistantProcIDs, sessionID)
		}
		c.mu.Unlock()
	}
	clearedH := false
	for _, c := range b.conns {
		if runtimeConnMatchesIdentity(c, h, hID, hPID, hProcID) {
			if c == h {
				clearedH = true
			}
			clearConnPID(c)
		}
	}
	if !clearedH {
		clearConnPID(h)
	}
	if entry, ok := b.closedWorkers[workerPID]; ok && entry.session == sessionID {
		if procID.Start == "" {
			procID = entry.procID
		}
		if !entry.revoked || !entry.attested {
			entry.revoked = true
			entry.attested = true
			b.closedWorkers[workerPID] = entry
		}
	}
	b.recordClosedWorkerLocked(hPID, hProcID, sessionID, workerPID, procID, true, true)
}

type runtimeAssistantWorker struct {
	host            *runtimeConn
	runtimePID, pid int
	procID          osproc.ProcIdentity
	session         string
	closed          bool
	revoked         bool
}

type closedAssistantWorker struct {
	runtimePID    int
	runtimeProcID osproc.ProcIdentity
	session       string
	procID        osproc.ProcIdentity
	revoked       bool
	attested      bool
}

func (b *runtimeRegistry) assistantWorkers() []runtimeAssistantWorker {
	return b.assistantWorkersFiltered(false, true, parentPID)
}

// closedAssistantWorkers returns only still-alive workers recorded in b.closedWorkers that are not currently active.
func (b *runtimeRegistry) closedAssistantWorkers() []runtimeAssistantWorker {
	return b.assistantWorkersFiltered(true, false, parentPID)
}

// allAssistantWorkers returns active assistant/guest workers plus any recently cleared worker whose OS process is
// still alive under the runtime, preventing a closing or revoked guest worker from impersonating Owner Assistant.
func (b *runtimeRegistry) allAssistantWorkers() []runtimeAssistantWorker {
	return b.assistantWorkersFiltered(true, true, parentPID)
}

func (b *runtimeRegistry) allAssistantWorkersWithParent(parent func(int) (int, error)) []runtimeAssistantWorker {
	if parent == nil {
		parent = parentPID
	}
	return b.assistantWorkersFiltered(true, true, parent)
}

func (b *runtimeRegistry) assistantWorkersFiltered(includeClosed, includeActive bool, parent func(int) (int, error)) []runtimeAssistantWorker {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var workers []runtimeAssistantWorker
	activePIDs := make(map[int]struct{})
	var deadConnClosed []runtimeAssistantWorker
	type connInfo struct {
		h      *runtimeConn
		pid    int
		procID osproc.ProcIdentity
	}
	var readyConns []connInfo
	for _, h := range b.conns {
		isClosedConn := h.superseded
		if !isClosedConn && h.peer != nil {
			select {
			case <-h.peer.Done():
				isClosedConn = true
			default:
			}
		}
		h.mu.Lock()
		if h.ready && h.hello.Caps.Assistant && h.pid > 0 {
			if !isClosedConn {
				readyConns = append(readyConns, connInfo{h: h, pid: h.pid, procID: h.procID})
			}
			attestedPIDs := make(map[int]struct{}, len(h.attestedPIDs)+len(h.assistantPIDs))
			for id, entry := range h.attestedPIDs {
				if entry.pid <= 0 {
					continue
				}
				if entry.procID.Start != "" && !entry.procID.StillIs(entry.pid) {
					continue
				}
				attestedPIDs[entry.pid] = struct{}{}
				if isClosedConn {
					if includeClosed {
						deadConnClosed = append(deadConnClosed, runtimeAssistantWorker{
							runtimePID: h.pid,
							pid:        entry.pid,
							procID:     entry.procID,
							session:    id,
							closed:     true,
						})
					}
					continue
				}
				activePIDs[entry.pid] = struct{}{}
				if includeActive {
					workers = append(workers, runtimeAssistantWorker{host: h, runtimePID: h.pid, pid: entry.pid, procID: entry.procID, session: id})
				}
			}
			for id, worker := range h.assistantPIDs {
				if worker <= 0 {
					continue
				}
				if _, taken := attestedPIDs[worker]; taken {
					continue
				}
				procID := h.assistantProcIDs[id]
				if procID.Start != "" && !procID.StillIs(worker) {
					continue
				}
				attestedPIDs[worker] = struct{}{}
				if isClosedConn {
					if includeClosed {
						deadConnClosed = append(deadConnClosed, runtimeAssistantWorker{
							runtimePID: h.pid,
							pid:        worker,
							procID:     procID,
							session:    id,
							closed:     true,
						})
					}
					continue
				}
				activePIDs[worker] = struct{}{}
				if includeActive {
					workers = append(workers, runtimeAssistantWorker{host: h, runtimePID: h.pid, pid: worker, procID: procID, session: id})
				}
			}
		}
		h.mu.Unlock()
	}
	if includeClosed {
		emittedClosed := make(map[int]struct{}, len(b.closedWorkers))
		for wpid, entry := range b.closedWorkers {
			if !closedWorkerAlive(wpid, entry, parent) {
				delete(b.closedWorkers, wpid)
				continue
			}
			if _, active := activePIDs[wpid]; active {
				continue
			}
			var host *runtimeConn
			for _, ci := range readyConns {
				if closedWorkerSameRuntime(entry, ci.pid, ci.procID) && (host == nil || ci.h.serial > host.serial) {
					host = ci.h
				}
			}
			emittedClosed[wpid] = struct{}{}
			workers = append(workers, runtimeAssistantWorker{
				host:       host,
				runtimePID: entry.runtimePID,
				pid:        wpid,
				procID:     entry.procID,
				session:    entry.session,
				closed:     true,
				revoked:    entry.revoked,
			})
		}
		for _, w := range deadConnClosed {
			if _, active := activePIDs[w.pid]; active {
				continue
			}
			if _, emitted := emittedClosed[w.pid]; emitted {
				continue
			}
			emittedClosed[w.pid] = struct{}{}
			workers = append(workers, w)
		}
	}
	return workers
}

func (b *runtimeRegistry) add(peer *rpc.Peer) *runtimeConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serial++
	h := &runtimeConn{serial: b.serial, peer: peer, watched: map[string]bool{}, watchTokens: map[string]uint64{}}
	b.conns[h.serial] = h
	return h
}

func (b *runtimeRegistry) remove(h *runtimeConn) []string {
	id := h.id()
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.conns, h.serial)
	for tok, rec := range b.originStarts {
		if rec.host == h {
			if rec.attestedSessionID == "" {
				rec.aborted = true
			}
			delete(b.originStarts, tok)
		}
	}
	for tok, rec := range b.guestStarts {
		if rec.host == h {
			if rec.attestedSessionID == "" {
				rec.aborted = true
			}
			delete(b.guestStarts, tok)
		}
	}
	b.drainConnWorkersLocked(h)
	var owned []string
	if !h.superseded {
		for sid, o := range b.owner {
			if o == h {
				owned = append(owned, sid)
			}
		}
	}
	b.leftUnlisted(id)
	b.leftRows(h, id)
	b.leftCodexClaims(id)
	b.agyWorkRemoveConnLocked(h, agyPresenceNow())
	b.recomputeOwners()
	if h.superseded {
		return nil
	}
	drop := map[string]struct{}{}
	for _, sid := range owned {
		if b.owner[sid] == nil {
			drop[sid] = struct{}{}
		}
	}
	if id != "" && b.byRuntime(id) == nil {
		for sid, k := range b.known {
			if k.runtime == id && b.owner[sid] == nil {
				drop[sid] = struct{}{}
			}
		}
	}
	if len(drop) == 0 {
		return nil
	}
	released := make([]string, 0, len(drop))
	for sid := range drop {
		released = append(released, sid)
	}
	return released
}

// recomputeOwners picks, for every listed session, the connection that answers for it. Two runtimes can list the
// same session: pi's web server lists sessions it can open from disk (status offline) while a pi in a terminal has
// one of them running. The one running it wins — a send must not reach a second writer of a file pi does not lock —
// and among equals the newest connection (a runtime that reconnected). Callers hold b.mu.
func (b *runtimeRegistry) recomputeOwners() {
	type claim struct {
		h    *runtimeConn
		live bool
	}
	best := map[string]claim{}
	for _, h := range b.conns {
		h.mu.Lock()
		for _, s := range h.sessions {
			c := claim{h: h, live: s.Status != proto.StatusOffline}
			o, seen := best[s.SessionID]
			if !seen || c.live && !o.live || c.live == o.live && h.serial > o.h.serial {
				best[s.SessionID] = c
			}
		}
		h.mu.Unlock()
	}
	b.owner = make(map[string]*runtimeConn, len(best))
	for id, c := range best {
		b.owner[id] = c.h
	}
}

// runtimeWatchAttempt is one registered session.watch RPC. The token changes for every explicit or automatic attempt;
// since is the sequence to resume from. A failure may clear watched only while it still belongs to this attempt.
type runtimeWatchAttempt struct {
	since int
	token uint64
}

// beginWatchLocked installs a fresh attempt while watched continues to suppress duplicate automatic calls, including
// while the RPC is pending. Callers hold b.mu and h.mu.
func (b *runtimeRegistry) beginWatchLocked(h *runtimeConn, id string, since int) runtimeWatchAttempt {
	h.nextWatchToken++
	if h.watched == nil {
		h.watched = map[string]bool{}
	}
	if h.watchTokens == nil {
		h.watchTokens = map[string]uint64{}
	}
	h.watched[id] = true
	h.watchTokens[id] = h.nextWatchToken
	return runtimeWatchAttempt{since: since, token: h.nextWatchToken}
}

// setSessions records a runtime's list and returns the watched sessions this connection has not been asked to watch
// yet (with the sequence and generation of each attempt), and the sessions it now runs that another runtime started
// for the hub lately, which it has not been told of yet (runtime.driven).
func (b *runtimeRegistry) setSessions(h *runtimeConn, list []proto.Session) (map[string]runtimeWatchAttempt, []string) {
	return b.setSessionList(h, list, agyRowExtras{}, nil)
}

func (b *runtimeRegistry) setSessionList(h *runtimeConn, list []proto.Session, agy agyRowExtras, waits map[runtimeInputKey]runtimeInputReport) (map[string]runtimeWatchAttempt, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	h.sessions = list
	h.sessionsListed = true
	if len(h.closed) > 0 {
		keepClosed := make(map[string]bool, len(h.closed))
		for _, s := range list {
			if !h.closed[s.SessionID] {
				continue
			}
			if s.Starting || s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
				delete(h.stopCauses, s.SessionID)
				continue
			}
			// Keep the closed mark only while an in-flight pre-close snapshot still reports
			// the session idle/done (not starting, working, blocked, offline, or archived).
			if !s.Archived && (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) {
				keepClosed[s.SessionID] = true
			}
		}
		if len(keepClosed) == 0 {
			h.closed = nil
		} else {
			h.closed = keepClosed
		}
	}
	h.agyPaneBackground = agy.background
	h.agyNative = agy.native
	h.inputWaits = b.reconcileInputs(h, list, waits)
	if h.hello.Runtime == agyRuntimeID && h.daemon == "" {
		h.agyPreviews = nextAgyPreviews(h.agyPreviews, list)
	}
	rt := h.hello.Runtime
	agent := h.hello.Agent
	if agent == "" {
		agent = rt
	}
	h.mu.Unlock()
	b.backAgain(rt) // its rows while it was away (runtimeaway.go): this list says what it has
	b.recomputeOwners()
	rewatch := map[string]runtimeWatchAttempt{}
	var driven []string
	now := time.Now()
	b.agyWorkObserveSessionsLocked(h, agent, list, agyPresenceNow())
	h.mu.Lock()
	isRemoteConn := h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
	for _, s := range list {
		if isRemoteConn {
			b.markRemoteLocked(s.SessionID)
		}
		if b.owner[s.SessionID] != h {
			continue // another runtime has it running (recomputeOwners)
		}
		if startedHere(s) {
			b.remember(h, s.SessionID, now)
		}
		if compact := b.compactions[s.SessionID]; compact != nil {
			if compact.runtime == h {
				compact.observe(s)
			} else if compact.silent && compact.state != nil &&
				(compact.state.State == proto.CompactionDone || compact.state.State == proto.CompactionFailed) &&
				(s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) {
				compact.postCompactWork = true
			}
		}
		if st, ok := b.started[s.SessionID]; ok && st.runtime != h.hello.Runtime && now.Sub(st.at) < drivenFor &&
			s.Status != proto.StatusOffline && !h.drivenTold[s.SessionID] {
			if h.drivenTold == nil {
				h.drivenTold = map[string]bool{}
			}
			h.drivenTold[s.SessionID] = true
			driven = append(driven, s.SessionID)
		}
		if since, ok := b.watching[s.SessionID]; ok && !h.watched[s.SessionID] {
			rewatch[s.SessionID] = b.beginWatchLocked(h, s.SessionID, since)
		}
	}
	h.mu.Unlock()
	return rewatch, driven
}

// assistantRuntimeByPrefix returns the newest ready assistant runtime whose runtime id prefixes id ("<runtime>-...").
func (b *runtimeRegistry) assistantRuntimeByPrefix(id string) (*runtimeConn, bool) {
	if b == nil || id == "" {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	for _, h := range b.conns {
		h.mu.Lock()
		ok := h.ready && h.hello.Caps.Assistant && h.hello.Runtime != "" && strings.HasPrefix(id, h.hello.Runtime+"-")
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	return best, best != nil
}

// unlistedAssistantRuntime reports a ready assistant runtime that has not yet pushed its first runtime.sessions list.
func (b *runtimeRegistry) unlistedAssistantRuntime() (string, bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var first *runtimeConn
	var label string
	for _, h := range b.conns {
		h.mu.Lock()
		pending := h.ready && h.hello.Caps.Assistant && !h.sessionsListed
		name := h.hello.Name
		if name == "" {
			name = h.hello.Runtime
		}
		h.mu.Unlock()
		if pending && (first == nil || h.serial < first.serial) {
			first, label = h, name
		}
	}
	if first == nil {
		return "", false
	}
	return label, true
}

func (b *runtimeRegistry) ownerOf(id string) *runtimeConn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.owner[id]
}

// agyCompanionRows are the rows the Antigravity companion on this computer (not a daemon's) lists now, each true when
// it marks the row agy_native (agyexited.go); nil when there are none.
func (b *runtimeRegistry) agyCompanionRows() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows map[string]bool
	for _, h := range b.conns {
		h.mu.Lock()
		if h.hello.Runtime == agyRuntimeID && h.daemon == "" {
			for _, s := range h.sessions {
				if b.owner[s.SessionID] != h {
					continue
				}
				if rows == nil {
					rows = make(map[string]bool, len(h.sessions))
				}
				rows[s.SessionID] = h.agyNative[s.SessionID]
			}
		}
		h.mu.Unlock()
	}
	return rows
}

// agyNativeRows are the rows the Antigravity companion lists as conversations Persona neither started nor continued
// (agy_native, agyexited.go), from the connections each such row is listed by now; nil when there are none.
func (b *runtimeRegistry) agyNativeRows() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows map[string]bool
	for _, h := range b.conns {
		h.mu.Lock()
		if h.hello.Runtime == agyRuntimeID && h.daemon == "" {
			for id := range h.agyNative {
				if b.owner[id] != h {
					continue
				}
				if rows == nil {
					rows = make(map[string]bool, len(h.agyNative))
				}
				rows[id] = true
			}
		}
		h.mu.Unlock()
	}
	return rows
}

// appendSessions appends every connected runtime's sessions to dst, each id once, in the order the runtimes connected:
// straight into the caller's list (sessionList's), not into a slice of their own grown row by row and copied again.
// Then the rows the runtimes that left are still listed with (runtimeaway.go). b.mu is held while each connection's
// rows are read under its h.mu, the order setSessions takes them in; nothing here calls out of the registry.
func (b *runtimeRegistry) appendSessions(dst []proto.Session) []proto.Session {
	if b == nil {
		return dst
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	conns := make([]*runtimeConn, 0, len(b.conns))
	for _, h := range b.conns {
		conns = append(conns, h)
	}
	sort.Slice(conns, func(i, j int) bool { return conns[i].serial < conns[j].serial })
	for _, h := range conns {
		h.mu.Lock()
		for i := range h.sessions {
			if b.owner[h.sessions[i].SessionID] == h {
				row := h.sessions[i]
				if compact := b.compactions[row.SessionID]; compact != nil {
					row.Compaction = compact.state
					if compact.silent && compact.state != nil {
						switch compact.state.State {
						case proto.CompactionRunning:
							if row.Status == proto.StatusWorking && compact.prevStatus != "" {
								row.Status = compact.prevStatus
							}
							if !compact.prevUpdatedAt.IsZero() {
								row.UpdatedAt = compact.prevUpdatedAt
							}
						case proto.CompactionDone, proto.CompactionFailed:
							if !compact.prevUpdatedAt.IsZero() && !compact.postCompactWork {
								if row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked {
									compact.postCompactWork = true
								} else {
									withinGrace := compact.state.FinishedAt != nil && !row.UpdatedAt.After(compact.state.FinishedAt.Add(5*time.Second))
									sameRev := compact.settledRev == 0 || row.Rev <= compact.settledRev
									sameTime := !compact.settledUpdatedAt.IsZero() && !row.UpdatedAt.After(compact.settledUpdatedAt)
									if (sameRev && (sameTime || withinGrace)) || (withinGrace && row.Rev <= compact.settledRev+1) {
										row.UpdatedAt = compact.prevUpdatedAt
									} else {
										compact.postCompactWork = true
									}
								}
							}
						}
					}
				}
				dst = append(dst, row)
			}
		}
		h.mu.Unlock()
	}
	return b.appendAway(dst)
}

func (b *runtimeRegistry) wasStarted(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.started[id]
	return ok
}

func (b *runtimeRegistry) agySnapshots() []agyRuntimeSnapshot {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []agyRuntimeSnapshot
	for _, h := range b.conns {
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		agent := h.hello.Agent
		if agent == "" {
			agent = h.hello.Runtime
		}
		if h.ready && agent == agyAgent {
			for i := range h.sessions {
				if b.owner[h.sessions[i].SessionID] == h {
					out = append(out, agyRuntimeSnapshot{host: h, row: h.sessions[i]})
				}
			}
		}
		h.mu.Unlock()
	}
	return out
}

// launcherOwners maps each launcher name the runtimes offer to the one connection that answers for it: the one
// connected first, so the form and session.start agree and do not change while both stay connected. The others'
// launcher of that name is not offered (logged once). A disabled engine runtime (b.hostOff) is left out before it can
// claim a name, so it never hides an enabled runtime's launcher of the same name. Callers hold b.mu.
func (b *runtimeRegistry) launcherOwners() map[string]*runtimeConn {
	conns := make([]*runtimeConn, 0, len(b.conns))
	for _, h := range b.conns {
		conns = append(conns, h)
	}
	sort.Slice(conns, func(i, j int) bool { return conns[i].serial < conns[j].serial })
	owners := map[string]*runtimeConn{}
	ownerIDs := map[string]string{}
	for _, h := range conns {
		h.mu.Lock()
		rt, ok := h.hello.Runtime, h.ready && h.hello.Caps.Start
		h.mu.Unlock()
		if !ok || b.hostOff != nil && b.hostOff(rt) {
			continue
		}
		for _, l := range h.launcherList() {
			name := l.Name
			if owners[name] != nil {
				b.warnOnce(fmt.Sprintf("launcher %d %s", h.serial, name), "runtime %s #%d: launcher %q is offered by runtime %s already; not offered twice",
					rt, h.serial, name, ownerIDs[name])
				continue
			}
			owners[name], ownerIDs[name] = h, rt
		}
	}
	return owners
}

// launchers are the runtimes' entries for the new-session form.
func (b *runtimeRegistry) launchers() []proto.Launcher {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Launcher
	for name, h := range b.launcherOwners() {
		l, _ := h.launcherNamed(name)
		h.mu.Lock()
		out = append(out, h.formLauncherLocked(l))
		h.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// formLauncherLocked is h's launcher l as the new-session form lists it. Agent, as for a Codex launcher
// (proto.Launcher.Agent): what it starts is not Claude Code, so the apps do not offer it where only Claude Code or
// Codex can run (the Persona assistant). The permission modes it lists only then: Claude Code's are the apps' own
// five (#8261). Callers hold h.mu.
func (h *runtimeConn) formLauncherLocked(l runtimeLauncher) proto.Launcher {
	agent := l.Agent
	if agent == "" {
		agent = h.hello.Agent
	}
	if agent == "" {
		agent = h.hello.Runtime
	}
	modes := l.PermissionModes
	if agent == "claude" {
		agent, modes = "", 0
	}
	assistant := h.hello.Caps.Assistant && l.Name == h.hello.Launcher
	assistantFor := ""
	if assistant && l.AssistantFor != l.Name { // only the launcher that runs the assistant says what it runs it for
		assistantFor = l.AssistantFor
	}
	builtinCompanion := h.builtinAgy && h.daemon == "" && h.hello.Runtime == agyRuntimeID && agent == agyAgent
	inboxPolicy := builtinCompanion && assistant && h.inboxPolicyLocked()
	guestIsolation := builtinCompanion && assistant && h.guestIsolationLocked()
	return proto.Launcher{Name: l.Name, Model: l.Model, Source: h.hello.Runtime, Agent: agent, QuotaScope: runtimeQuotaScope(h.hello.Runtime, l.Name), PromptOptional: l.PromptOptional,
		Assistant: assistant, SupervisionPolicy: assistant && h.hello.Caps.SupervisionPolicy, InboxPolicy: inboxPolicy, GuestIsolation: guestIsolation, AssistantFor: assistantFor, AutoAccept: l.AutoAccept, DisplayName: l.DisplayName, PermissionModes: modes,
		BuiltinCompanion: builtinCompanion}
}

// launcherRuntime is the runtime offering a launcher name, nil when none does.
func (b *runtimeRegistry) launcherRuntime(name string) *runtimeConn {
	if b == nil || name == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.launcherOwners()[name]
}

func (b *runtimeRegistry) watch(h *runtimeConn, id string, since int, history string, parent context.Context) runtimeWatchAttempt {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur, ok := b.watching[id]; !ok || since > cur || history != "" && history != b.lastHistory[id] {
		b.watching[id] = since
	}
	if history != "" {
		b.lastHistory[id] = history
	}
	if parent != nil {
		b.watchParents[id] = parent
	} else {
		delete(b.watchParents, id)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return b.beginWatchLocked(h, id, since)
}

// watchFailed releases a failed attempt so the next list can retry it. watched is connection-private: clearing h's
// current attempt cannot clear another owner's state, whether this connection is temporarily not the owner or another
// connection has taken over. The registered serial fences a departed connection, while the token fences newer attempts
// and unwatch/reset generations. Success deliberately has no registry write: watched covers pending and established watches.
func (b *runtimeRegistry) watchFailed(h *runtimeConn, id string, token uint64) {
	if b == nil || h == nil || token == 0 {
		return
	}
	if h.onWatchFailed != nil {
		defer h.onWatchFailed()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h {
		return
	}
	if _, ok := b.watching[id]; !ok {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watched[id] && h.watchTokens[id] == token {
		delete(h.watched, id)
		delete(h.watchTokens, id)
	}
}

func (b *runtimeRegistry) unwatch(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.watching, id)
	delete(b.lastHistory, id)
	delete(b.watchParents, id)
	for _, h := range b.conns {
		h.mu.Lock()
		delete(h.watched, id)
		delete(h.watchTokens, id)
		h.mu.Unlock()
	}
}

// watchedOn: the hub watches session id, and connection h was asked to watch it (watch, setSessions).
func (b *runtimeRegistry) watchedOn(h *runtimeConn, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	_, watching := b.watching[id]
	return watching && h.watched[id]
}

// watchParent is the connection a transcriptMoved watch must inherit, including when the original watch was runtime-only.
// A parent already gone is forgotten rather than given a persistent replacement.
func (b *runtimeRegistry) watchParent(id string) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	parent := b.watchParents[id]
	if parent != nil && parent.Err() != nil {
		delete(b.watchParents, id)
		return nil
	}
	return parent
}

// lastPushed is the last seq pushed for a watched session (0: not watched, or nothing yet).
func (b *runtimeRegistry) lastPushed(id string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.watching[id]
}

// pushed tracks the current history's cursor, including replacements that shorten it.
func (b *runtimeRegistry) pushed(id string, seq int, history string, reset bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.watching[id]
	if !ok {
		return
	}
	if reset || history != "" && history != b.lastHistory[id] || seq > cur {
		b.watching[id] = seq
	}
	if history != "" {
		b.lastHistory[id] = history
	}
}

// sessionInPane is the session a runtime runs in the terminal pane (its list's pane_id, as own writes it: node ownPane
// takes the node's own herdr session off), "" when none says so. Only sessions it lists as running: a pane outlives
// the pi that told it.
func (b *runtimeRegistry) sessionInPane(pane string, own func(string) string) string {
	if b == nil || pane == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		h.mu.Lock()
		for _, s := range h.sessions {
			// The hint as the node writes panes, or bare as an extension that does not name the session sends it.
			if p := h.panes[s.SessionID]; p != "" && (p == pane || own(p) == pane) && s.Status != proto.StatusOffline {
				h.mu.Unlock()
				return s.SessionID
			}
		}
		h.mu.Unlock()
	}
	return ""
}

// markClosed records that session.close succeeded on h for id, immediately evicting any stale listed row from h
// without forgetting b.known[id] (so history reads still route to h) while waiting for the runtime's next snapshot.
func (b *runtimeRegistry) markClosed(h *runtimeConn, id string) {
	if b == nil || h == nil || id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	h.sessions = slices.DeleteFunc(h.sessions, func(s proto.Session) bool { return s.SessionID == id })
	if h.closed == nil {
		h.closed = map[string]bool{}
	}
	h.closed[id] = true
	h.mu.Unlock()
	b.recomputeOwners()
}

// rowOf is the row of the runtime that answers for session id (ownerOf), with that runtime.
func (b *runtimeRegistry) rowOf(id string) (proto.Session, *runtimeConn, bool) {
	h := b.ownerOf(id)
	if h == nil {
		return proto.Session{}, nil, false
	}
	s, ok := h.row(id)
	return s, h, ok
}

// unlistedRuntimeByPrefix reports a ready runtime matching id's "<runtime>-" prefix that has not pushed its first
// runtime.sessions list yet.
func (b *runtimeRegistry) unlistedRuntimeByPrefix(id string) (string, bool) {
	if b == nil || id == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var first *runtimeConn
	var label string
	for _, h := range b.conns {
		h.mu.Lock()
		pending := h.ready && !h.sessionsListed && h.hello.Runtime != "" && strings.HasPrefix(id, h.hello.Runtime+"-")
		name := h.hello.Name
		if name == "" {
			name = h.hello.Runtime
		}
		h.mu.Unlock()
		if pending && (first == nil || h.serial < first.serial) {
			first, label = h, name
		}
	}
	if first == nil {
		return "", false
	}
	return label, true
}

// hasListedRuntimePrefix reports whether any ready connected runtime using id's "<runtime>-" prefix has already
// pushed its initial runtime.sessions list.
func (b *runtimeRegistry) hasListedRuntimePrefix(id string) bool {
	return len(b.listedByPrefix(id)) > 0
}

// listedByPrefix returns ready connected runtimes using id's "<runtime>-" prefix that have already pushed their
// initial runtime.sessions list.
func (b *runtimeRegistry) listedByPrefix(id string) []*runtimeConn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*runtimeConn
	for _, h := range b.conns {
		h.mu.Lock()
		listed := h.ready && h.sessionsListed && h.hello.Runtime != "" && strings.HasPrefix(id, h.hello.Runtime+"-")
		h.mu.Unlock()
		if listed {
			out = append(out, h)
		}
	}
	return out
}
