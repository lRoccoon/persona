package convattention

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A silent supervision round can change unread state on main. A silent reaction
// can do so on any assistant chat. Both keep the full audit transcript intact.
const (
	conversationAttentionKey = "assistant.conversation_attention.v2"
	// ScanPages is how many pages of the conversation's tail a scan reads at most before it fails open; the root's
	// owner result history reads its tail as far (supervise_owner_result.go).
	ScanPages = 4
)

type conversationAttentionEntry struct {
	Rev    int64 `json:"rev"`
	Silent bool  `json:"silent"`
	// Track is a candidate hint only. Reaction requires proof at exactly Rev.
	Track      bool      `json:"track_reactions,omitempty"`
	Reaction   bool      `json:"reaction,omitempty"`
	HasVisible bool      `json:"has_visible,omitempty"`
	VisibleAt  time.Time `json:"visible_at,omitzero"`
	Failed     bool      `json:"failed,omitempty"`
}

type conversationAttentionBook struct {
	mu      sync.Mutex
	loaded  bool
	entries map[string]conversationAttentionEntry

	routeOnce    sync.Once
	routeMain    string
	routeMachine string

	// scans are the classifications Refresh runs off the node's read loop. They have a lock of their own: the list
	// handler takes it on that loop, and mu is held across a store write.
	scans histguard.AttentionScans
}

// conversationAttentionCacheKey is safe as a Postgres JSONB object key and collision-free even if a legacy
// machine or session ID contains '|': each side is percent-escaped and joined with '|' (matching the root's
// supervise_background.go's '|' convention). The former NUL separator caused Postgres JSONB writes to fail
// with SQLSTATE 22P05; reads and saves still accept and migrate that legacy encoding.
func conversationAttentionCacheKey(machine, session string) string {
	return url.PathEscape(machine) + "|" + url.PathEscape(session)
}

func conversationAttentionLegacyKey(machine, session string) string {
	return machine + "\x00" + session
}

func conversationAttentionHasNULKey(entries map[string]conversationAttentionEntry) bool {
	for k := range entries {
		if strings.ContainsRune(k, '\x00') {
			return true
		}
	}
	return false
}

// normalizeConversationAttentionEntries rewrites any legacy NUL-delimited keys to the JSONB-safe form so
// loaded state remains readable and subsequent PutSetting writes never emit \u0000.
func normalizeConversationAttentionEntries(raw map[string]conversationAttentionEntry) map[string]conversationAttentionEntry {
	out := make(map[string]conversationAttentionEntry, len(raw))
	for k, v := range raw {
		if !strings.ContainsRune(k, '\x00') {
			out[k] = v
		}
	}
	for k, v := range raw {
		machine, session, ok := strings.Cut(k, "\x00")
		if !ok {
			continue
		}
		migrated := conversationAttentionCacheKey(machine, session)
		if existing, exists := out[migrated]; !exists || v.Rev > existing.Rev {
			out[migrated] = v
		}
	}
	return out
}

func (c *Component) loadConversationAttentionLocked(ctx context.Context) bool {
	b := &c.convAttention
	if b.loaded {
		return true
	}
	var loaded map[string]conversationAttentionEntry
	if st := c.host.Store(); st != nil {
		if _, err := st.Setting(ctx, conversationAttentionKey, &loaded); err != nil {
			c.host.Logf("load conversation attention: %v", err)
			return false
		}
	}
	b.entries = normalizeConversationAttentionEntries(loaded)
	b.loaded = true
	return true
}

// MainRoute is the main conversation and its route's machine as the settings said at the first call
// (Host.SettingsMainRoute). The inventory reads it only before the first cached profile; once a profile exists, it
// uses that fresher snapshot instead.
func (c *Component) MainRoute() (session, machine string) {
	b := &c.convAttention
	b.routeOnce.Do(func() {
		b.routeMain, b.routeMachine = c.host.SettingsMainRoute(context.Background())
	})
	return b.routeMain, b.routeMachine
}

func (c *Component) conversationAttentionCached(machine, session string, rev int64) (conversationAttentionEntry, bool) {
	if rev == 0 {
		return conversationAttentionEntry{}, false
	}
	b := &c.convAttention
	b.mu.Lock()
	defer b.mu.Unlock()
	if !c.loadConversationAttentionLocked(context.Background()) {
		return conversationAttentionEntry{}, false
	}
	e, ok := b.entries[conversationAttentionCacheKey(machine, session)]
	if !ok || e.Rev != rev {
		if legacy, legacyOK := b.entries[conversationAttentionLegacyKey(machine, session)]; legacyOK && legacy.Rev == rev {
			return legacy, true
		}
	}
	return e, ok && e.Rev == rev
}

func (c *Component) putConversationAttention(ctx context.Context, machine, session string, entry conversationAttentionEntry) {
	if entry.Rev == 0 {
		return
	}
	b := &c.convAttention
	b.mu.Lock()
	defer b.mu.Unlock()
	if !c.loadConversationAttentionLocked(ctx) {
		return
	}
	if b.entries == nil || conversationAttentionHasNULKey(b.entries) {
		b.entries = normalizeConversationAttentionEntries(b.entries)
	}
	key := conversationAttentionCacheKey(machine, session)
	entry.Track = entry.Track || b.entries[key].Track
	b.entries[key] = entry
	c.saveAttentionLocked(ctx)
}

func (c *Component) saveAttentionLocked(ctx context.Context) {
	b := &c.convAttention
	if st := c.host.Store(); st != nil {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(writeCtx, conversationAttentionKey, b.entries); err != nil {
			c.host.Logf("save conversation attention: %v", err)
		}
	}
}

// failConversationAttention negatively caches one failed revision. The result
// stays unread, but a list refresh does not repeat the same failing RPC.
func (c *Component) failConversationAttention(machine, session string, rev int64) (conversationAttentionEntry, bool) {
	if rev != 0 {
		c.putConversationAttention(context.Background(), machine, session, conversationAttentionEntry{Rev: rev, Failed: true})
	}
	return conversationAttentionEntry{}, false
}

// finishConversationAttention caches only a revision the node still lists as
// the same completed turn. A transient disconnect, active work/compaction, or
// superseded revision leaves the scan unsettled without persisting Failed: true
// so a later stable list at the same revision can re-scan cleanly.
func (c *Component) finishConversationAttention(machine, session string, rev int64, entry conversationAttentionEntry) (conversationAttentionEntry, bool) {
	if c.host.NodeLayer() {
		current, ok := c.host.NodeSession(machine, session)
		if !ok || current.Rev != rev || current.Starting || current.Compaction.Running() ||
			(current.Status != proto.StatusDone && current.Status != proto.StatusIdle) {
			return conversationAttentionEntry{}, false
		}
	}
	c.putConversationAttention(context.Background(), machine, session, entry)
	return entry, true
}

// mainConversationAttention classifies one revision. Older pages are read only
// while the newest round is silent and an earlier visible round has not been
// found. A failed or incomplete scan fails open as unread and is negatively
// cached only until the revision changes, never hidden as a silent success.
func (c *Component) mainConversationAttention(ctx context.Context, machine, session string, rev int64) (conversationAttentionEntry, bool) {
	if rev == 0 { // without a revision, a cached silent verdict could outlive a later genuine input
		return conversationAttentionEntry{}, false
	}
	if cached, ok := c.conversationAttentionCached(machine, session, rev); ok {
		if cached.Failed {
			return conversationAttentionEntry{}, false
		}
		return cached, true
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var all []proto.Item
	earliest := 0
	for range ScanPages {
		params := map[string]any{"session_id": session, "turns": 8, "lazy_images": true, "fold_work": true}
		if earliest > 0 {
			params["before_seq"] = earliest
		}
		var page struct {
			Items      []proto.Item `json:"items"`
			MoreBefore bool         `json:"more_before"`
			More       bool         `json:"more"`
			HasMore    bool         `json:"has_more"`
		}
		if err := c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, params, &page); err != nil {
			return c.failConversationAttention(machine, session, rev)
		}
		if len(page.Items) == 0 && len(all) == 0 {
			return c.failConversationAttention(machine, session, rev)
		}
		if len(page.Items) > 0 && page.Items[0].Seq == earliest && len(all) > 0 {
			return c.failConversationAttention(machine, session, rev) // no paging progress
		}
		all = append(append([]proto.Item(nil), page.Items...), all...)
		rounds := transcript.SupervisionRoundVisibilities(all)
		silentLatest := false
		reaction := false
		if len(rounds) == 0 {
			if len(page.Items) == 0 || !(page.MoreBefore || page.More || page.HasMore || earliest > 0) {
				return c.failConversationAttention(machine, session, rev)
			}
		} else {
			latest := rounds[len(rounds)-1]
			if latest.Silent && !latest.Closed {
				// Open is a state, not a failed RPC: it can become closed on
				// the next list with the same revision and must remain re-read.
				return conversationAttentionEntry{}, false
			}
			if !latest.Silent {
				entry := conversationAttentionEntry{Rev: rev, HasVisible: true, VisibleAt: latest.End}
				return c.finishConversationAttention(machine, session, rev, entry)
			}
			silentLatest = true
			reaction = transcript.LatestSilentReaction(all)
			for i := len(rounds) - 2; i >= 0; i-- {
				if !rounds[i].Silent {
					entry := conversationAttentionEntry{Rev: rev, Reaction: reaction, Silent: true, HasVisible: true, VisibleAt: rounds[i].End}
					return c.finishConversationAttention(machine, session, rev, entry)
				}
			}
		}
		firstSeq := 0
		if len(all) > 0 {
			firstSeq = all[0].Seq
		}
		more := page.MoreBefore || page.More || page.HasMore
		if !more || firstSeq <= 1 && firstSeq != 0 {
			if !silentLatest {
				return c.failConversationAttention(machine, session, rev)
			}
			entry := conversationAttentionEntry{Rev: rev, Reaction: reaction, Silent: true}
			return c.finishConversationAttention(machine, session, rev, entry)
		}
		if len(page.Items) == 0 {
			return c.failConversationAttention(machine, session, rev) // the page said more history existed but made no progress
		}
		earliest = page.Items[0].Seq
		if earliest <= 0 {
			return c.failConversationAttention(machine, session, rev)
		}
	}
	return c.failConversationAttention(machine, session, rev)
}

// Refresh computes one newly seen revision once, not once per inventory decoration, so the inventory only reads the
// resulting classification. The root's setSessions calls it after a list arrives, on the read loop of the node
// connection the list came in on, and the scan reads the conversation from that same node: only that loop reads the
// answer. Waited for there, the read ran into its 15 s deadline after every finished main-chat turn and held every
// reply and event of the node meanwhile (#16214). So the scan runs on a goroutine of its own, and the machine's list is
// published again once its verdict is in.
func (c *Component) Refresh(sess proto.Session, mainSession, mainMachine string) {
	if sess.Rev == 0 || sess.Starting || sess.Compaction.Running() || (sess.Status != proto.StatusDone && sess.Status != proto.StatusIdle) {
		return
	}
	if (sess.SessionID != mainSession || sess.MachineID != mainMachine) && (!sess.Assistant || !c.tracksReaction(sess.MachineID, sess.SessionID)) {
		return
	}
	key := conversationAttentionCacheKey(sess.MachineID, sess.SessionID)
	scan := histguard.NewAttentionScan(sess.MachineID, sess.SessionID, sess.Rev, sess.Status, sess.LastText, sess.UpdatedAt)
	if c.convAttention.scans.Want(key, scan) {
		go c.runConversationAttention(key)
	}
}

// runConversationAttention classifies the revisions Refresh asks for, the newest each time, until none is left. A
// cached verdict settles its revision; an open round does not, so the next list reads it again. The scan bounds itself
// (15 s) as it did on the read loop; one still in flight when the manager's run ends can reach the closed store once,
// within those 15 s.
func (c *Component) runConversationAttention(key string) {
	for {
		scan, ok := c.convAttention.scans.Take(key)
		if !ok {
			return
		}
		if _, cached := c.conversationAttentionCached(scan.Machine(), scan.Session(), scan.Rev()); !cached {
			if _, ok := c.mainConversationAttention(context.Background(), scan.Machine(), scan.Session(), scan.Rev()); ok {
				c.host.PublishSessions(scan.Machine()) // the row reads the verdict (Apply)
			}
		}
		if _, cached := c.conversationAttentionCached(scan.Machine(), scan.Session(), scan.Rev()); cached {
			c.convAttention.scans.Settle(key, scan.Rev())
		} else {
			c.convAttention.scans.NoteUnsettled(key, scan)
		}
	}
}

// Candidate is whether a row's fields leave it to the cached verdict: the assistant's finished turn, unread or idle,
// not starting and with no card waiting. The inventory applies the verdict (Apply) to such a main conversation's row.
func Candidate(assistant bool, status, state string, starting bool, pending int) bool {
	return assistant && status == proto.StatusDone && !starting &&
		(state == proto.StateUnread || state == proto.StateIdle) && pending == 0
}

// Apply reads only the classification already computed by the scans Refresh starts. It never invokes the transcript
// scanner on the inventory's hot path; a cache miss stays unread rather than guessing.
func (c *Component) Apply(row *proto.Session, mainSession, mainMachine string) {
	entry, ok := c.conversationAttentionCached(row.MachineID, row.SessionID, row.Rev)
	if (row.SessionID != mainSession || row.MachineID != mainMachine) && (!ok || !entry.Reaction || !row.Assistant || row.PendingInteractions != 0) {
		return
	}
	unseen := entry.HasVisible && (entry.VisibleAt.IsZero() || !fleetstate.SeenFinishedTurn(entry.VisibleAt, row.SeenAt))
	if row.UnseenResult {
		// A nonblocking card can outlive a silent supervision round. Wait for
		// the existing revision scan before adding a second mark to its row.
		row.UnseenResult = ok && !entry.Failed && unseen
		return
	}
	if !ok || !entry.Silent {
		return
	}
	if unseen {
		row.State = proto.StateUnread
		return
	}
	row.State = proto.StateIdle
}

// TrackReaction lets the inventory schedule its existing tail scan on an
// ordinary assistant chat without reading every conversation at startup.
// A registered candidate alone never suppresses a notification or an unread.
func (c *Component) TrackReaction(ctx context.Context, machine, session string) {
	b := &c.convAttention
	b.mu.Lock()
	defer b.mu.Unlock()
	if !c.loadConversationAttentionLocked(ctx) {
		return
	}
	key := conversationAttentionCacheKey(machine, session)
	e := b.entries[key]
	if e.Track {
		return
	}
	e.Track = true
	b.entries[key] = e
	c.saveAttentionLocked(ctx)
}

func (c *Component) tracksReaction(machine, session string) bool {
	b := &c.convAttention
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.loadConversationAttentionLocked(context.Background()) && b.entries[conversationAttentionCacheKey(machine, session)].Track
}

// SilentReaction checks push and channel mirrors against the exact revision.
// If the inventory scan has not finished yet, a sender may read that revision
// itself. No node RPC runs on the node read loop.
func (c *Component) SilentReaction(ctx context.Context, machine string, sess proto.Session) bool {
	if !sess.Assistant || sess.PendingInteractions > 0 || sess.AwaitsReply || sess.State == proto.StateNeedsYou || sess.Starting ||
		(sess.Status != proto.StatusDone && sess.Status != proto.StatusIdle) || !assistantwire.NormalFinish(sess) || !c.tracksReaction(machine, sess.SessionID) {
		return false
	}
	e, ok := c.mainConversationAttention(ctx, machine, sess.SessionID, sess.Rev)
	return ok && e.Reaction
}
