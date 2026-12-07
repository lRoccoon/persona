package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// After a transient failed automatic compaction a session waits agyIdleRetryCooldown before the next try, doubling
// with each failure in a row up to agyIdleRetryCooldownMax (#17260). Permanent unreadable/missing session errors
// (such as "Failed to read session …" or not_found/session_unreadable) are latched as uncompactable and persisted in
// session state so restarts do not keep spawning Antigravity ACP workers until row.UpdatedAt advances or context
// tokens drop below the threshold.
const (
	agyIdleRetryCooldown    = 5 * time.Minute
	agyIdleRetryCooldownMax = 4 * time.Hour

	// The reaper sweeps once a minute. Allow an extra sweep while the last turn is still recent.
	agyWarmCompactGrace  = time.Minute
	agyWarmCompactMaxAge = 3 * time.Minute

	// Proactive idle sweeps skip dormant sessions older than this so lowering thresholds or
	// restarting the node does not wake multi-day-old finished sessions, burn tokens, and refresh
	// their updated_at timestamps into the top of the runtime's bounded recent session list.
	// When IdleMinutes is near MaxAgyIdleAutoCompactMinutes (1440m = 24h), retain a bounded
	// grace window past IdleMinutes so periodic sweeps still have time to run.
	agyIdleCompactMaxAge      = 24 * time.Hour
	agyIdleCompactMaxAgeGrace = time.Hour
)

// agyIdleMaxAge returns the upper idle-age bound for proactive idle sweeps.
func agyIdleMaxAge(idleMinutes int) time.Duration {
	minIdle := time.Duration(idleMinutes) * time.Minute
	return max(agyIdleCompactMaxAge, minIdle+agyIdleCompactMaxAgeGrace)
}

// agyIdleRetryDelay is the wait after failures failed attempts in a row.
func agyIdleRetryDelay(failures int) time.Duration {
	d := agyIdleRetryCooldown
	for i := 1; i < failures && d < agyIdleRetryCooldownMax; i++ {
		d *= 2
	}
	return min(d, agyIdleRetryCooldownMax)
}

// agyIdleCompactMaxConcurrent bounds how many automatic idle compactions can run concurrently across a node
// so a cold start or periodic sweep does not spawn an unbounded storm of Antigravity ACP workers at once.
var agyIdleCompactMaxConcurrent = 2

func (n *Node) tryAcquireAgyIdleSlot() bool {
	max := agyIdleCompactMaxConcurrent
	if max <= 0 {
		max = 1
	}
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	if n.agyIdleInFlight >= max {
		return false
	}
	n.agyIdleInFlight++
	return true
}

func (n *Node) releaseAgyIdleSlot() {
	n.agyIdleMu.Lock()
	if n.agyIdleInFlight > 0 {
		n.agyIdleInFlight--
	}
	n.agyIdleMu.Unlock()
}

func (n *Node) agyNow() time.Time {
	n.agyIdleMu.Lock()
	clock := n.agyIdleClock
	n.agyIdleMu.Unlock()
	if clock != nil {
		return clock()
	}
	return time.Now()
}

type agyIdleUncompactableState struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

type agyIdleCompactedState struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

type agyIdleState struct {
	host               *runtimeConn
	gen                uint64
	attemptToken       uint64
	warmAttempt        bool
	safeIdleSince      time.Time
	warmIdleSince      time.Time
	lastRowTime        time.Time
	lastTokens         int
	attempted          bool
	compactedRowAt     time.Time
	lastAttempt        time.Time
	failures           int // failed attempts in a row, for agyIdleRetryDelay
	uncompactable      bool
	uncompactableRowAt time.Time
}

type agyIdleAttempt struct {
	token             uint64
	previousAttempted bool
	previousAt        time.Time
	previousWarm      bool
}

// isAgyIdleUnreadableError reports whether err indicates a permanently unreadable or missing Antigravity session
// that will not succeed on blind retries (compatible with both plain error text and structured not_found errors).
func isAgyIdleUnreadableError(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "not_found", "conversation_deleted":
			return true
		}
		if len(re.Data) > 0 {
			var data struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal(re.Data, &data) == nil {
				switch data.Reason {
				case "session_unreadable", proto.NotFoundNoTranscript, proto.NotFoundUnknownSession:
					return true
				}
			}
		}
		if isAgyIdleUnreadableMessage(re.Message) {
			return true
		}
	}
	return isAgyIdleUnreadableMessage(err.Error())
}

func isAgyIdleUnreadableMessage(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "failed to read session") ||
		strings.Contains(lower, "session_unreadable") ||
		strings.Contains(lower, "invalidsession") ||
		strings.Contains(lower, "invalid session") ||
		strings.Contains(lower, "antigravity conversation not found") ||
		strings.Contains(lower, "antigravity session is closed") ||
		strings.Contains(lower, "conversation not found") ||
		strings.Contains(lower, "session not found")
}

func (n *Node) persistedAgyIdleUncompactable(id string) (time.Time, bool) {
	if n.state == nil || id == "" {
		return time.Time{}, false
	}
	st, ok := n.state.get(id)
	if !ok || st.AgyIdleUncompactable == nil {
		return time.Time{}, false
	}
	return st.AgyIdleUncompactable.RowUpdatedAt, true
}

func (n *Node) persistAgyIdleUncompactable(id string, rowUpdatedAt time.Time) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleUncompactable != nil && v.AgyIdleUncompactable.RowUpdatedAt.Equal(rowUpdatedAt) {
			return false
		}
		v.AgyIdleUncompactable = &agyIdleUncompactableState{RowUpdatedAt: rowUpdatedAt}
		return true
	})
}

func (n *Node) clearPersistedAgyIdleUncompactable(id string) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleUncompactable == nil {
			return false
		}
		v.AgyIdleUncompactable = nil
		return true
	})
}

func (n *Node) persistedAgyIdleCompacted(id string) (time.Time, bool) {
	if n.state == nil || id == "" {
		return time.Time{}, false
	}
	st, ok := n.state.get(id)
	if !ok || st.AgyIdleCompacted == nil {
		return time.Time{}, false
	}
	return st.AgyIdleCompacted.RowUpdatedAt, true
}

func (n *Node) persistAgyIdleCompacted(id string, rowUpdatedAt time.Time) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleCompacted != nil && v.AgyIdleCompacted.RowUpdatedAt.Equal(rowUpdatedAt) {
			return false
		}
		v.AgyIdleCompacted = &agyIdleCompactedState{RowUpdatedAt: rowUpdatedAt}
		return true
	})
}

func (n *Node) clearPersistedAgyIdleCompacted(id string) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleCompacted == nil {
			return false
		}
		v.AgyIdleCompacted = nil
		return true
	})
}

type agyIdlePruneCandidate struct {
	id    string
	host  *runtimeConn
	state *agyIdleState
	gen   uint64
}

func runtimeConnClosed(h *runtimeConn) bool {
	if h == nil || h.peer == nil {
		return false
	}
	select {
	case <-h.peer.Done():
		return true
	default:
		return false
	}
}

func (b *runtimeRegistry) hasUnlistedAgyRuntime(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if runtimeConnClosed(h) {
			continue
		}
		h.mu.Lock()
		agent := h.hello.Agent
		if agent == "" {
			agent = h.hello.Runtime
		}
		pending := h.ready && agent == agyAgent && h.hello.Runtime == rt && !h.sessionsListed
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

type agyRuntimeSnapshot struct {
	host *runtimeConn
	row  proto.Session
}

func (n *Node) agyIdlePolicyPath() string {
	if n == nil || n.dir == "" {
		return ""
	}
	return filepath.Join(n.dir, "agy-idle-compaction.json")
}

func (n *Node) persistAgyIdlePolicy(p assistantwire.AgyIdleCompaction) {
	path := n.agyIdlePolicyPath()
	if path == "" {
		return
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func (n *Node) loadPersistedAgyIdlePolicy() *assistantwire.AgyIdleCompaction {
	path := n.agyIdlePolicyPath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var p assistantwire.AgyIdleCompaction
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	norm := p.Normalize()
	return &norm
}

func (n *Node) setAgyIdleCompaction(p assistantwire.AgyIdleCompaction) {
	norm := p.Normalize()
	n.agyIdleMu.Lock()
	n.agyIdlePolicy = &norm
	n.agyIdlePolicyLoaded = true
	n.agyIdleMu.Unlock()
	n.persistAgyIdlePolicy(norm)
}

func (n *Node) agyIdleCompactionPolicy() assistantwire.AgyIdleCompaction {
	n.agyIdleMu.Lock()
	if n.agyIdlePolicy != nil {
		p := n.agyIdlePolicy.Normalize()
		n.agyIdleMu.Unlock()
		return p
	}
	loaded := n.agyIdlePolicyLoaded
	n.agyIdlePolicyLoaded = true
	n.agyIdleMu.Unlock()
	if !loaded {
		if persisted := n.loadPersistedAgyIdlePolicy(); persisted != nil {
			n.agyIdleMu.Lock()
			if n.agyIdlePolicy == nil {
				n.agyIdlePolicy = persisted
			}
			p := n.agyIdlePolicy.Normalize()
			n.agyIdleMu.Unlock()
			return p
		}
	}
	return assistantwire.DefaultAgyIdleCompaction()
}

// agyIdleAssistant recognizes assistant conversations that run in project directories, including scheduled ones
// started before the node saved the runtime's assistant role.
func (n *Node) agyIdleAssistant(id string) bool {
	if n.state != nil {
		if st, ok := n.state.get(id); ok && (st.RuntimeAssistant || st.TaskExecution || st.IsMain) {
			return true
		}
	}
	return n.isAssistantSession(id)
}

type agyIdleThresholds struct {
	assistantwire.AgyIdleThresholds
	assistant  bool
	warmTokens int
}

func (n *Node) agyIdleLimits(p assistantwire.AgyIdleCompaction, id string, assistant bool) agyIdleThresholds {
	mainOrLead := slices.Contains(p.MainCompactSessions, id)
	assistant = assistant || mainOrLead || n.agyIdleAssistant(id)
	limits := agyIdleThresholds{AgyIdleThresholds: p.For(assistant), assistant: assistant}
	// Every Assistant conversation compacts between turns at the window, not only main and leads: one the owner keeps
	// talking in otherwise never reaches the idle backstop and grows to the runtime's own mid-turn limit (#24940).
	// Task Agents keep their idle thresholds.
	if assistant && p.MainCompactWindow > 0 {
		limits.warmTokens = p.MainCompactWindow
	}
	return limits
}

func (n *Node) setPendingInteractionSessions(ids []string) {
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = true
		}
	}
	n.agyIdleMu.Lock()
	n.pendingIxSessions = next
	n.agyIdleMu.Unlock()
}

func (n *Node) hasPendingInteraction(id string) bool {
	if id == "" {
		return false
	}
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	return n.pendingIxSessions[id]
}

func (n *Node) isKeptSession(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.kept[id]
}

// isManagedAgySession reports whether id is a Persona-managed Antigravity session (either an assistant/direction
// conversation or a Persona-started task Agent).
func (n *Node) isManagedAgySession(id string) bool {
	if id == "" {
		return false
	}
	if n.isAssistantSession(id) {
		return true
	}
	if n.state != nil {
		if _, ok := n.state.get(id); ok {
			return true
		}
	}
	if n.runtimes != nil && n.runtimes.wasStarted(id) {
		return true
	}
	return n.isKeptSession(id)
}

func agySessionRowSafeIdle(row proto.Session) bool {
	if row.SessionID == "" || row.Archived || row.IsSubagent || row.Starting || row.StartError != "" {
		return false
	}
	if row.Status != proto.StatusIdle && row.Status != proto.StatusDone {
		return false
	}
	if row.State == proto.StateWorking || row.State == proto.StateNeedsYou {
		return false
	}
	if row.PendingInteractions > 0 || len(row.Queued) > 0 {
		return false
	}
	if row.BackgroundWorking || row.BackgroundWaiting || len(row.Background) > 0 || row.WokeByTask || row.Loop != nil {
		return false
	}
	for _, sub := range row.Subagents {
		if sub.Running {
			return false
		}
	}
	for _, wf := range row.Workflows {
		if wf.Running {
			return false
		}
	}
	return true
}

func (n *Node) agySessionSafeIdle(h *runtimeConn, row proto.Session) bool {
	return n.agySessionSafeIdleCheck(h, row, true)
}

func (n *Node) agySessionSafeIdleCheck(h *runtimeConn, row proto.Session, checkGuestCwd bool) bool {
	if h == nil || h.peer == nil || runtimeConnClosed(h) || h.agent() != agyAgent {
		return false
	}
	if !agySessionRowSafeIdle(row) {
		return false
	}
	if n.reload.Preparing() {
		return false
	}
	id := row.SessionID
	if n.runtimes != nil && n.runtimes.ownerOf(id) != h {
		return false
	}
	if !n.isManagedAgySession(id) {
		return false
	}
	if n.runtimes != nil && n.runtimes.compacting(id) {
		return false
	}
	if n.activeAsks.active(id) || n.hasPendingInteraction(id) {
		return false
	}
	if n.state != nil {
		if !n.recordsLoaded() {
			return false
		}
		if _, revoked := n.state.revokedGuestKind(id); revoked {
			return false
		}
		if _, ok := n.state.hasGuestRoomID(id); ok {
			return false
		}
		if st, ok := n.state.get(id); ok && (st.SegmentRetired || len(st.Tasks) > 0 || st.IsSubagent || st.Guest != nil || strings.TrimSpace(st.GuestKind) != "" || st.GuestRoomID != "" || st.RevokedGuestRoomID != "") {
			return false
		}
	}
	if checkGuestCwd {
		if isGuest, _, _, _, _ := n.guestSessionInfoFast(id, row.Cwd); isGuest {
			return false
		}
	}
	if _, _, held := n.agyOpenIn(id); held {
		return false
	}
	return true
}

func (n *Node) deleteAgyIdleCandidates(drop []agyIdlePruneCandidate) {
	if len(drop) == 0 {
		return
	}
	n.agyIdleMu.Lock()
	for _, c := range drop {
		cur, ok := n.agyIdleSessions[c.id]
		if !ok || cur != c.state {
			continue
		}
		if cur != nil && cur.gen != c.gen {
			continue
		}
		delete(n.agyIdleSessions, c.id)
	}
	n.agyIdleMu.Unlock()
}

func (n *Node) observeAgySessions(h *runtimeConn, list []proto.Session) {
	if h == nil || runtimeConnClosed(h) || h.agent() != agyAgent {
		return
	}
	now := n.agyNow()
	policy := n.agyIdleCompactionPolicy()
	seen := make(map[string]bool, len(list))
	for _, row := range list {
		if row.SessionID == "" {
			continue
		}
		// Multiple AGY companions can be connected on one node (e.g. CLI + Desktop); only the current
		// owner of a session updates its idle compaction state so a non-owner cannot reset latch/cooldown.
		if n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h {
			continue
		}
		seen[row.SessionID] = true
		thresholds := n.agyIdleLimits(policy, row.SessionID, false)
		safe := n.agySessionSafeIdleCheck(h, row, false)
		// Re-check ownership after agySessionSafeIdle (which performs agyOpenIn disk I/O) so an older
		// companion returning late cannot overwrite a newer owner's st.host or reset its latch/cooldown.
		if runtimeConnClosed(h) {
			return
		}
		if n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h {
			delete(seen, row.SessionID)
			continue
		}
		n.updateAgyIdleState(h, row, safe, thresholds, now)
	}
	// Only prune entries that belonged to h (leaving other AGY companions' state intact), and verify
	// outside agyIdleMu that no other companion owns the session and no reconnecting companion for the
	// same runtime id is still awaiting its initial session list.
	var stale []agyIdlePruneCandidate
	n.agyIdleMu.Lock()
	for id, st := range n.agyIdleSessions {
		if seen[id] {
			continue
		}
		if st == nil {
			stale = append(stale, agyIdlePruneCandidate{id: id})
		} else if st.host == nil || st.host == h {
			stale = append(stale, agyIdlePruneCandidate{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	n.agyIdleMu.Unlock()
	if len(stale) == 0 {
		return
	}
	var drop []agyIdlePruneCandidate
	for _, c := range stale {
		if n.runtimes != nil && n.runtimes.ownerOf(c.id) != nil {
			continue
		}
		if c.host != nil && n.runtimes != nil && n.runtimes.hasUnlistedAgyRuntime(c.host.id()) {
			continue
		}
		drop = append(drop, c)
	}
	n.deleteAgyIdleCandidates(drop)
}

func (n *Node) updateAgyIdleState(h *runtimeConn, row proto.Session, safe bool, limits agyIdleThresholds, now time.Time) (idleSince, warmSince time.Time) {
	persistedRowAt, hasPersisted := n.persistedAgyIdleUncompactable(row.SessionID)
	persistedCompactedAt, hasCompacted := n.persistedAgyIdleCompacted(row.SessionID)
	clearPersisted := false
	clearCompacted := false
	func() {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		if n.agyIdleSessions == nil {
			n.agyIdleSessions = map[string]*agyIdleState{}
		}
		st := n.agyIdleSessions[row.SessionID]
		if st == nil {
			st = &agyIdleState{}
			n.agyIdleSessions[row.SessionID] = st
		}
		if hasPersisted && !st.uncompactable {
			st.uncompactable = true
			st.uncompactableRowAt = persistedRowAt
		}
		if hasCompacted && !st.attempted && st.lastAttempt.IsZero() {
			st.attempted = true
			st.compactedRowAt = persistedCompactedAt
		}
		if h != nil {
			st.host = h
		}
		tokenThreshold := limits.ContextTokens
		if limits.warmTokens > 0 {
			if st.warmAttempt {
				tokenThreshold = limits.warmTokens
			} else if (hasPersisted || hasCompacted) && st.lastAttempt.IsZero() {
				// A session restored after a restart could have been compacted under either trigger.
				tokenThreshold = min(tokenThreshold, limits.warmTokens)
			}
		}
		if int(row.ContextTokens) < tokenThreshold {
			st.attempted = false
			st.compactedRowAt = time.Time{}
			st.lastAttempt = time.Time{}
			st.attemptToken = 0
			st.warmAttempt = false
			st.failures = 0
			if st.uncompactable || hasPersisted {
				st.uncompactable = false
				st.uncompactableRowAt = time.Time{}
				clearPersisted = true
			}
			if hasCompacted {
				clearCompacted = true
			}
		} else if st.uncompactable && !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.uncompactableRowAt) {
			st.uncompactable = false
			st.uncompactableRowAt = time.Time{}
			st.attempted = false
			st.compactedRowAt = time.Time{}
			st.lastAttempt = time.Time{}
			st.failures = 0
			st.warmAttempt = false
			clearPersisted = true
			if hasCompacted {
				clearCompacted = true
			}
		} else if st.attempted && !st.compactedRowAt.IsZero() && st.attemptToken == 0 &&
			(row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || (!row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.compactedRowAt.Add(5*time.Second)))) {
			// Real activity (a new working/blocked turn or a timestamp past post-compact settlement) clears the compaction watermark.
			st.attempted = false
			st.compactedRowAt = time.Time{}
			st.lastAttempt = time.Time{}
			st.failures = 0
			st.warmAttempt = false
			clearCompacted = true
		} else if !st.attempted && st.failures > 0 && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.lastAttempt) {
			st.lastAttempt = time.Time{}
			st.failures = 0
			st.warmAttempt = false
		}
		if !safe {
			st.safeIdleSince = time.Time{}
			st.warmIdleSince = time.Time{}
			st.lastRowTime = row.UpdatedAt
			st.lastTokens = int(row.ContextTokens)
			st.gen++
			return
		}
		// Start the short grace when we actually observe safe idle. The row timestamp alone may predate a guard
		// clearing (for example a pending interaction), and newer activity restarts the grace.
		if st.warmIdleSince.IsZero() || st.warmIdleSince.After(now) || row.UpdatedAt.After(st.lastRowTime) {
			st.warmIdleSince = now
		}
		if st.safeIdleSince.IsZero() {
			if !row.UpdatedAt.IsZero() && !row.UpdatedAt.After(now) {
				st.safeIdleSince = row.UpdatedAt
			} else {
				st.safeIdleSince = now
			}
		} else if st.safeIdleSince.After(now) {
			// On a wall-clock rollback, reset safeIdleSince to now rather than an older row.UpdatedAt so
			// rollback cannot immediately trip IdleMinutes and trigger a false compaction.
			st.safeIdleSince = now
		} else if !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.safeIdleSince) {
			if row.UpdatedAt.After(now) {
				st.safeIdleSince = now
			} else {
				st.safeIdleSince = row.UpdatedAt
			}
		}
		st.lastRowTime = row.UpdatedAt
		st.lastTokens = int(row.ContextTokens)
		st.gen++
		idleSince, warmSince = st.safeIdleSince, st.warmIdleSince
	}()
	if clearPersisted {
		n.clearPersistedAgyIdleUncompactable(row.SessionID)
	}
	if clearCompacted {
		n.clearPersistedAgyIdleCompacted(row.SessionID)
	}
	return idleSince, warmSince
}

type agyIdleMatch struct {
	idleFor   time.Duration
	threshold int
	warm      bool
}

// agyIdleReady returns a zero threshold when no automatic compaction may start.
func (n *Node) agyIdleReady(h *runtimeConn, row proto.Session, policy agyIdleThresholds, now time.Time, proactive bool) agyIdleMatch {
	tokens := int(row.ContextTokens)
	age := now.Sub(row.UpdatedAt)
	warm := proactive && policy.warmTokens > 0 && tokens >= policy.warmTokens &&
		!row.UpdatedAt.IsZero() && age >= 0 && age <= agyWarmCompactMaxAge
	if !policy.Enabled || (!warm && tokens < policy.ContextTokens) {
		return agyIdleMatch{}
	}
	maxAge := agyIdleMaxAge(policy.IdleMinutes)
	// Skip dormant sessions (or rows with unknown last activity) before running disk I/O in
	// agySessionSafeIdle on every periodic sweep. Pre-input compaction (proactive == false)
	// still runs when the session is explicitly woken by a new message.
	if proactive && !warm && (row.UpdatedAt.IsZero() || age > maxAge) {
		return agyIdleMatch{}
	}
	if h == nil || h.peer == nil || runtimeConnClosed(h) || h.agent() != agyAgent {
		return agyIdleMatch{}
	}
	if n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h {
		return agyIdleMatch{}
	}
	safe := n.agySessionSafeIdle(h, row)
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h) {
		return agyIdleMatch{}
	}
	idleSince, warmSince := n.updateAgyIdleState(h, row, safe, policy, now)
	if !safe || idleSince.IsZero() {
		return agyIdleMatch{}
	}
	match := agyIdleMatch{idleFor: now.Sub(idleSince)}
	minIdle := time.Duration(policy.IdleMinutes) * time.Minute
	idleEligible := tokens >= policy.ContextTokens && match.idleFor >= minIdle
	if idleEligible && proactive && (row.UpdatedAt.IsZero() || age < 0 || age > maxAge || match.idleFor > maxAge) {
		idleEligible = false
	}
	switch {
	case idleEligible:
		match.threshold = policy.ContextTokens
	case warm && now.Sub(warmSince) >= agyWarmCompactGrace:
		match = agyIdleMatch{idleFor: now.Sub(warmSince), threshold: policy.warmTokens, warm: true}
	default:
		return match
	}
	n.agyIdleMu.Lock()
	st := n.agyIdleSessions[row.SessionID]
	latched := st != nil && st.attempted
	uncompactable := st != nil && st.uncompactable
	cooling := st != nil && !st.lastAttempt.IsZero() && now.Sub(st.lastAttempt) < agyIdleRetryDelay(st.failures)
	n.agyIdleMu.Unlock()
	if latched || uncompactable || cooling {
		return agyIdleMatch{idleFor: match.idleFor}
	}
	return match
}

func (n *Node) markAgyIdleAttempt(h *runtimeConn, id string, now time.Time, warm bool) agyIdleAttempt {
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	if n.agyIdleSessions == nil {
		n.agyIdleSessions = map[string]*agyIdleState{}
	}
	st := n.agyIdleSessions[id]
	if st == nil {
		st = &agyIdleState{}
		n.agyIdleSessions[id] = st
	}
	n.agyAttemptSeq++
	attempt := agyIdleAttempt{
		token: n.agyAttemptSeq, previousAttempted: st.attempted,
		previousAt: st.lastAttempt, previousWarm: st.warmAttempt,
	}
	if h != nil {
		st.host = h
	}
	st.attemptToken = attempt.token
	st.warmAttempt = warm
	st.attempted = true
	st.lastAttempt = now
	st.gen++
	return attempt
}

func (n *Node) recordAgyIdleSuccess(h *runtimeConn, id string, attempt agyIdleAttempt, rowUpdatedAt time.Time) {
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return
	}
	watermark := rowUpdatedAt
	if h != nil {
		if cur, ok := h.row(id); ok && cur.UpdatedAt.After(watermark) {
			watermark = cur.UpdatedAt
		}
	}
	persist := false
	n.agyIdleMu.Lock()
	if st := n.agyIdleSessions[id]; st != nil && attempt.token != 0 && st.attemptToken == attempt.token {
		st.attemptToken = 0
		if st.lastRowTime.After(watermark) {
			watermark = st.lastRowTime
		}
		st.compactedRowAt = watermark
		st.gen++
		persist = true
	}
	n.agyIdleMu.Unlock()
	if persist {
		n.persistAgyIdleCompacted(id, watermark)
	}
}

func (n *Node) recordAgyIdleFailure(h *runtimeConn, id string, now time.Time, attempt agyIdleAttempt) {
	n.recordAgyIdleFailureWithCause(h, id, now, attempt, false, time.Time{})
}

func (n *Node) recordAgyIdleFailureWithCause(h *runtimeConn, id string, now time.Time, attempt agyIdleAttempt, permanent bool, rowUpdatedAt time.Time) {
	staleOwner := runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h)
	persist := false
	n.agyIdleMu.Lock()
	st := n.agyIdleSessions[id]
	if st == nil || attempt.token == 0 || st.attemptToken != attempt.token {
		n.agyIdleMu.Unlock()
		return
	}
	st.attemptToken = 0
	if staleOwner {
		st.attempted = attempt.previousAttempted
		st.lastAttempt = attempt.previousAt
		st.warmAttempt = attempt.previousWarm
	} else if permanent && (st.lastRowTime.IsZero() || !st.lastRowTime.After(rowUpdatedAt)) {
		st.attempted = false
		st.lastAttempt = now
		st.failures = 0
		st.uncompactable = true
		st.uncompactableRowAt = rowUpdatedAt
		persist = true
	} else {
		st.attempted = false
		st.lastAttempt = now
		st.failures++
	}
	st.gen++
	n.agyIdleMu.Unlock()
	if persist {
		n.persistAgyIdleUncompactable(id, rowUpdatedAt)
	}
}

func (n *Node) pruneStaleAgyIdleStates(snaps []agyRuntimeSnapshot) {
	live := make(map[string]bool, len(snaps))
	for _, snap := range snaps {
		live[snap.row.SessionID] = true
	}
	type hostAdopt struct {
		id      string
		newHost *runtimeConn
		state   *agyIdleState
		gen     uint64
	}
	var adopt []hostAdopt
	var check []agyIdlePruneCandidate
	n.agyIdleMu.Lock()
	for _, snap := range snaps {
		if snap.host == nil {
			continue
		}
		if st := n.agyIdleSessions[snap.row.SessionID]; st != nil && st.host != snap.host {
			adopt = append(adopt, hostAdopt{id: snap.row.SessionID, newHost: snap.host, state: st, gen: st.gen})
		}
	}
	for id, st := range n.agyIdleSessions {
		if live[id] {
			continue
		}
		if st == nil {
			check = append(check, agyIdlePruneCandidate{id: id})
		} else {
			check = append(check, agyIdlePruneCandidate{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	n.agyIdleMu.Unlock()

	if len(adopt) > 0 {
		var verified []hostAdopt
		for _, a := range adopt {
			if !runtimeConnClosed(a.newHost) && (n.runtimes == nil || n.runtimes.ownerOf(a.id) == a.newHost) {
				verified = append(verified, a)
			}
		}
		if len(verified) > 0 {
			n.agyIdleMu.Lock()
			for _, a := range verified {
				if cur, ok := n.agyIdleSessions[a.id]; ok && cur == a.state && cur.gen == a.gen {
					cur.host = a.newHost
					cur.gen++
				}
			}
			n.agyIdleMu.Unlock()
		}
	}

	if len(check) == 0 {
		return
	}
	var drop []agyIdlePruneCandidate
	for _, c := range check {
		if n.runtimes != nil && n.runtimes.ownerOf(c.id) != nil {
			continue
		}
		if c.host != nil {
			if !runtimeConnClosed(c.host) {
				if _, ok := c.host.row(c.id); ok {
					continue
				}
			}
			if n.runtimes != nil && n.runtimes.hasUnlistedAgyRuntime(c.host.id()) {
				continue
			}
		}
		drop = append(drop, c)
	}
	n.deleteAgyIdleCandidates(drop)
}

// sweepAgyIdleCompactions proactively compacts Persona-managed Antigravity sessions whose context and safe-idle
// duration have both crossed their thresholds.
func (n *Node) sweepAgyIdleCompactions(ctx context.Context, now time.Time) {
	if n.runtimes == nil || n.reload.Preparing() {
		return
	}
	snaps := n.runtimes.agySnapshots()
	n.pruneStaleAgyIdleStates(snaps)
	policy := n.agyIdleCompactionPolicy()
	if !policy.Enabled {
		return
	}
	for _, snap := range snaps {
		limits := n.agyIdleLimits(policy, snap.row.SessionID, false)
		if match := n.agyIdleReady(snap.host, snap.row, limits, now, true); match.threshold == 0 {
			continue
		}
		if !n.tryAcquireAgyIdleSlot() {
			break
		}
		go n.runAgyIdleCompaction(ctx, snap.host, snap.row.SessionID)
	}
}

func (n *Node) runAgyIdleCompaction(ctx context.Context, h *runtimeConn, id string) {
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			n.releaseAgyIdleSlot()
		}
	}()
	unlock, ok := n.typing.tryLock(id)
	if !ok {
		return
	}
	defer unlock()
	if ctx.Err() != nil {
		return
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return
	}
	row, ok := h.row(id)
	if !ok {
		return
	}
	now := n.agyNow()
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), id, false)
	match := n.agyIdleReady(h, row, limits, now, true)
	if match.threshold == 0 {
		return
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return
	}
	attempt := n.markAgyIdleAttempt(h, id, now, match.warm)
	rowUpdatedAt := row.UpdatedAt
	compaction, err := n.startRuntimeCompactionLocked(ctx, h, id, limits.assistant, true, false)
	if err != nil {
		permanent := isAgyIdleUnreadableError(err)
		n.recordAgyIdleFailureWithCause(h, id, n.agyNow(), attempt, permanent, rowUpdatedAt)
		if permanent {
			n.logger.Printf("agy %s: idle auto-compact skipped until activity (unreadable session): %v", id, err)
		} else {
			n.logger.Printf("agy %s: idle auto-compact start failed: %v", id, err)
		}
		return
	}
	n.logger.Printf("agy %s: idle %s with %d tokens (>= %d), auto-compacting", id, match.idleFor.Round(time.Second), row.ContextTokens, match.threshold)
	handOffSlot = true
	go func() {
		defer n.releaseAgyIdleSlot()
		<-compaction.done
		if failure := compaction.failureMessage(); failure != "" {
			permanent := isAgyIdleUnreadableMessage(failure)
			n.recordAgyIdleFailureWithCause(h, id, n.agyNow(), attempt, permanent, rowUpdatedAt)
			if permanent {
				n.logger.Printf("agy %s: idle auto-compact skipped until activity (unreadable session): %s", id, failure)
			} else {
				n.logger.Printf("agy %s: idle auto-compact failed: %s", id, failure)
			}
		} else {
			n.recordAgyIdleSuccess(h, id, attempt, rowUpdatedAt)
		}
	}()
}

func isAgySkipPreInputCompactCommand(text string, images int) bool {
	if images > 0 {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return true
	}
	switch strings.ToLower(fields[0]) {
	case "/compact", "/clear", "/new", "/exit", "/quit", "/reset":
		return true
	default:
		return false
	}
}

// agyIdleCompactBeforeInput ensures an idle Antigravity session over both thresholds is compacted before delivering
// new input. If a silent idle compaction is already in flight, it waits for it to finish so the input lands cleanly
// right after compaction. Failures are logged and never block delivering the caller's message.
func (n *Node) agyIdleCompactBeforeInput(ctx context.Context, h *runtimeConn, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	if h == nil || h.agent() != agyAgent || id == "" {
		return nil
	}
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return nil
	}
	if isAgySkipPreInputCompactCommand(text, len(images)) {
		return nil
	}
	// If an automatic silent compaction is already running (e.g. triggered by the idle sweep right before this input),
	// wait for it to finish before taking the input lock or delivering the message.
	if active := n.runtimes.activeCompaction(id); active != nil && active.silent {
		select {
		case <-active.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if n.state != nil {
		if rk, revoked := n.state.revokedGuestKind(id); revoked {
			if rk == guestMeeting {
				return errRoomRecord
			}
			return errGuestAgent
		}
	}
	if !lockHeld {
		unlock := n.typing.lock(id)
		defer unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if active := n.runtimes.activeCompaction(id); active != nil && active.silent {
			select {
			case <-active.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if n.state != nil {
			if rk, revoked := n.state.revokedGuestKind(id); revoked {
				if rk == guestMeeting {
					return errRoomRecord
				}
				return errGuestAgent
			}
		}
	}
	if isGuest, _, _, _, _ := n.guestSessionInfoFast(id, ""); isGuest {
		return nil
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return nil
	}
	row, ok := h.row(id)
	if !ok {
		return nil
	}
	now := n.agyNow()
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), id, isAssistant)
	// The short grace is for proactive compaction between messages. A send only starts the existing idle backstop.
	match := n.agyIdleReady(h, row, limits, now, false)
	if match.threshold == 0 {
		return nil
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return nil
	}
	if !n.tryAcquireAgyIdleSlot() {
		return nil
	}
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			n.releaseAgyIdleSlot()
		}
	}()
	attempt := n.markAgyIdleAttempt(h, id, now, false)
	rowUpdatedAt := row.UpdatedAt
	compaction, err := n.startRuntimeCompactionLocked(ctx, h, id, limits.assistant, true, false)
	if err != nil {
		if n.state != nil {
			if _, revoked := n.state.revokedGuestKind(id); revoked {
				return err
			}
		}
		permanent := isAgyIdleUnreadableError(err)
		n.recordAgyIdleFailureWithCause(h, id, n.agyNow(), attempt, permanent, rowUpdatedAt)
		if permanent {
			n.logger.Printf("agy %s: pre-input auto-compact skipped until activity (unreadable session): %v", id, err)
		} else {
			n.logger.Printf("agy %s: pre-input auto-compact start failed (continuing send): %v", id, err)
		}
		return nil
	}
	n.logger.Printf("agy %s: pre-input auto-compact after %s idle with %d tokens (>= %d)", id, match.idleFor.Round(time.Second), row.ContextTokens, match.threshold)
	recordFailure := func() {
		if failure := compaction.failureMessage(); failure != "" {
			permanent := isAgyIdleUnreadableMessage(failure)
			n.recordAgyIdleFailureWithCause(h, id, n.agyNow(), attempt, permanent, rowUpdatedAt)
			if permanent {
				n.logger.Printf("agy %s: pre-input auto-compact skipped until activity (unreadable session): %s", id, failure)
			} else {
				n.logger.Printf("agy %s: pre-input auto-compact failed: %s", id, failure)
			}
		} else {
			n.recordAgyIdleSuccess(h, id, attempt, rowUpdatedAt)
		}
	}
	select {
	case <-compaction.done:
		recordFailure()
	case <-ctx.Done():
		handOffSlot = true
		go func() {
			defer n.releaseAgyIdleSlot()
			<-compaction.done
			recordFailure()
		}()
		return ctx.Err()
	}
	return nil
}
