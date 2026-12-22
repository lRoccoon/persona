package topics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	conversationTopicHistoryPages        = 8
	conversationTopicPageSize            = 200
	conversationTopicInitialWindowSeqs   = conversationTopicHistoryPages * conversationTopicPageSize
	conversationTopicInputRunes          = 24000
	conversationTopicItemRunes           = 2000
	conversationTopicSendResultRunes     = 300
	conversationTopicIDMaxRunes          = 64
	conversationTopicTitleMaxRunes       = 160
	conversationTopicResolutionMaxRunes  = 1000
	conversationTopicRefMaxRunes         = 512
	conversationTopicMaxTokens           = 4000
	conversationTopicContinuationPasses  = 8
	conversationTopicErrorBackoffBase    = 30 * time.Second
	conversationTopicErrorBackoffMax     = 15 * time.Minute
	conversationTopicMaxFailures         = 5
	conversationTopicNotReadyBackoffBase = 5 * time.Second
	conversationTopicNotReadyBackoffMax  = 5 * time.Minute
	conversationTopicPausedBackoffMax    = 24 * time.Hour
	conversationTopicNotReadyMaxRetries  = 5
	// conversationTopicFailureWriteTimeout bounds the detached failure-board write. The organizer context has a
	// three-minute deadline and may already be expired when a real model deadline lands, so the failure commit must
	// not inherit that expired context.
	conversationTopicFailureWriteTimeout = 5 * time.Second
)

type JSONModel interface {
	JSONRequest(context.Context, ai.Request, any) error
}

type ConversationTopicBackoff struct {
	Signature string    `json:"-"`
	Failures  int       `json:"-"`
	Until     time.Time `json:"-"`
	Transient bool      `json:"-"`
	Paused    bool      `json:"-"`
	// manual carries an owner-requested refresh into its retry timers, which may outlive the running job.
	manual        bool
	pinnedLimit   bool
	errorFailures int
	watermark     conversationTopicWatermark
}

type conversationTopicWatermark struct {
	seq int
	id  string
}

type ConversationTopicWorkerBook struct {
	Mu      sync.Mutex                              `json:"-"`
	Now     func() time.Time                        `json:"-"`
	After   func(time.Duration, func()) *time.Timer `json:"-"`
	Running map[string]bool                         `json:"-"`
	Dirty   map[string]bool                         `json:"-"`
	Force   map[string]bool                         `json:"-"`
	Backoff map[string]ConversationTopicBackoff     `json:"-"`
	// manual marks a running job that an owner refresh requested, including one merged into an automatic pass.
	manual   map[string]bool
	timers   map[string]*time.Timer
	timerGen map[string]uint64
}

type conversationTopicJob struct {
	machine string
	id      string
	force   bool
	manual  bool
}

func conversationTopicJobKey(key db.AssistantConversationTopicKey) string {
	return key.MachineID + "\x00" + key.LogicalConversationID
}

func (c *Component) conversationTopicsNow() time.Time {
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	nowFn := b.Now
	b.Mu.Unlock()
	if nowFn != nil {
		return nowFn()
	}
	return time.Now()
}

func conversationTopicScaledBackoff(failures int, base, ceiling time.Duration) time.Duration {
	if failures <= 1 {
		return base
	}
	delay := base
	for i := 1; i < failures && delay < ceiling; i++ {
		delay *= 2
		if delay > ceiling {
			return ceiling
		}
	}
	return delay
}

func conversationTopicBackoffDelay(failures int) time.Duration {
	return conversationTopicScaledBackoff(failures, conversationTopicErrorBackoffBase, conversationTopicErrorBackoffMax)
}

func conversationTopicNotReadyDelay(failures int) time.Duration {
	return conversationTopicScaledBackoff(failures, conversationTopicNotReadyBackoffBase, conversationTopicNotReadyBackoffMax)
}

func conversationTopicFailureSignature(resolved ConversationTopicResolved, snapshot *db.AssistantConversationTopicSnapshot) string {
	coveredSeq, coveredID := 0, ""
	if snapshot != nil {
		coveredSeq = snapshot.Board.CoveredThroughSeq
		coveredID = snapshot.Board.CoveredThroughItemID
	}
	return fmt.Sprintf("%s\x00%d\x00%d\x00%d\x00%d\x00%s",
		resolved.Logical.History, resolved.Logical.Epoch, resolved.Logical.ProjectionVersion, resolved.Logical.Revision, coveredSeq, coveredID)
}

func (b *ConversationTopicWorkerBook) stopTimerLocked(jobKey string) {
	if b.timerGen == nil {
		b.timerGen = map[string]uint64{}
	}
	b.timerGen[jobKey]++
	if t := b.timers[jobKey]; t != nil {
		t.Stop()
		delete(b.timers, jobKey)
	}
}

func conversationTopicsAllUserOverridesAtLimit(topics []db.AssistantConversationTopicRow) bool {
	overrides := 0
	for _, row := range topics {
		if row.DeletedAt == nil && row.UserOverride {
			overrides++
		}
	}
	return overrides >= db.AssistantConversationTopicsMost
}

func (c *Component) conversationTopicsBackoffActive(key db.AssistantConversationTopicKey, signature string, snapshot *db.AssistantConversationTopicSnapshot, force bool, history *ConversationTopicHistory) bool {
	jobKey := conversationTopicJobKey(key)
	b := &c.conversationTopicWorkers
	if force {
		b.Mu.Lock()
		delete(b.Backoff, jobKey)
		b.stopTimerLocked(jobKey)
		b.Mu.Unlock()
		return false
	}
	now := c.conversationTopicsNow()
	b.Mu.Lock()
	defer b.Mu.Unlock()
	entry, ok := b.Backoff[jobKey]
	if !ok || entry.Failures <= 0 {
		return false
	}
	if entry.pinnedLimit {
		return now.Before(entry.Until) && snapshot != nil && snapshot.Board.Freshness == "error" &&
			conversationTopicsAllUserOverridesAtLimit(snapshot.Topics)
	}
	hasWatermark := entry.watermark != (conversationTopicWatermark{})
	if entry.Signature != signature || (hasWatermark && history != nil && history.watermark() != entry.watermark) {
		delete(b.Backoff, jobKey)
		b.stopTimerLocked(jobKey)
		return false
	}
	if !entry.Transient {
		if hasWatermark {
			// Check the latest input first, even when duplicate item events marked the board stale.
			if history == nil {
				return false
			}
		} else if snapshot == nil || snapshot.Board.Freshness != "error" {
			return false
		}
	}
	exhausted := entry.errorFailures >= conversationTopicMaxFailures && history != nil
	return exhausted || now.Before(entry.Until)
}

func (c *Component) conversationTopicsRecordError(key db.AssistantConversationTopicKey, signature string, minDelay time.Duration, pinnedLimit bool, watermark conversationTopicWatermark) (int, time.Duration) {
	jobKey := conversationTopicJobKey(key)
	now := c.conversationTopicsNow()
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if b.Backoff == nil {
		b.Backoff = map[string]ConversationTopicBackoff{}
	}
	b.stopTimerLocked(jobKey)
	entry := b.Backoff[jobKey]
	if entry.Signature != signature && !(pinnedLimit && entry.pinnedLimit) {
		entry = ConversationTopicBackoff{}
	}
	entry.Signature = signature
	if !pinnedLimit && watermark != (conversationTopicWatermark{}) {
		entry.watermark = watermark
		entry.errorFailures++
		entry.Failures = entry.errorFailures
	} else if entry.Transient {
		entry.Failures = 1
	} else {
		entry.Failures++
	}
	entry.Transient = false
	entry.Paused = false
	entry.pinnedLimit = pinnedLimit
	delay := max(minDelay, conversationTopicBackoffDelay(entry.Failures))
	entry.Until = now.Add(delay)
	b.Backoff[jobKey] = entry
	return entry.Failures, delay
}

func (c *Component) conversationTopicsRecordTransient(key db.AssistantConversationTopicKey, signature string) (int, time.Duration) {
	return c.conversationTopicsRecordTransientWithBounds(key, signature, false, 0, conversationTopicNotReadyBackoffMax)
}

func (c *Component) conversationTopicsRecordTransientWithBounds(key db.AssistantConversationTopicKey, signature string, paused bool, minDelay, maxDelay time.Duration) (int, time.Duration) {
	jobKey := conversationTopicJobKey(key)
	now := c.conversationTopicsNow()
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	if b.Backoff == nil {
		b.Backoff = map[string]ConversationTopicBackoff{}
	}
	entry := b.Backoff[jobKey]
	if entry.Signature != signature {
		entry = ConversationTopicBackoff{Signature: signature}
	}
	if entry.Transient && entry.Paused == paused {
		entry.Failures++
	} else {
		entry.Failures = 1
		entry.Transient = true
		entry.Paused = paused
		entry.pinnedLimit = false
	}
	delay := conversationTopicNotReadyDelay(entry.Failures)
	if minDelay > delay {
		delay = minDelay
	}
	if maxDelay > 0 && delay > maxDelay {
		delay = maxDelay
	}
	entry.Until = now.Add(delay)
	b.Backoff[jobKey] = entry
	failures := entry.Failures
	b.Mu.Unlock()
	return failures, delay
}

func (c *Component) scheduleConversationTopicRetry(key db.AssistantConversationTopicKey, delay time.Duration) {
	if c.host.RunCtx().Err() != nil {
		return
	}
	jobKey := conversationTopicJobKey(key)
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	entry, ok := b.Backoff[jobKey]
	if !ok {
		b.Mu.Unlock()
		return
	}
	// A retry belongs to the pass that created it. Direct organization calls have no running job and count as an
	// explicit request; an automatic job's retries stop with automatic organization.
	manual := b.manual[jobKey] || !b.Running[jobKey]
	entry.manual = manual
	b.Backoff[jobKey] = entry
	b.stopTimerLocked(jobKey)
	gen := b.timerGen[jobKey]
	afterFn := b.After
	if afterFn == nil {
		afterFn = time.AfterFunc
	}
	b.Mu.Unlock()
	if !c.generationJobAllowed(manual) {
		b.Mu.Lock()
		delete(b.Backoff, jobKey)
		b.Mu.Unlock()
		return
	}

	timer := afterFn(delay, func() {
		b.Mu.Lock()
		if b.timerGen[jobKey] != gen {
			b.Mu.Unlock()
			return
		}
		delete(b.timers, jobKey)
		manual := false
		if entry, ok := b.Backoff[jobKey]; ok {
			// The scheduled retry is due now. Keep the failure counts so another miss escalates.
			entry.Until = time.Time{}
			manual = entry.manual
			b.Backoff[jobKey] = entry
		}
		b.Mu.Unlock()
		if c.host.RunCtx().Err() != nil {
			return
		}
		c.enqueueConversationTopicJob(conversationTopicJob{machine: key.MachineID, id: key.LogicalConversationID, manual: manual})
	})
	if timer == nil {
		return
	}
	b.Mu.Lock()
	if b.timerGen[jobKey] == gen && c.host.RunCtx().Err() == nil {
		if b.timers == nil {
			b.timers = map[string]*time.Timer{}
		}
		b.timers[jobKey] = timer
	} else {
		timer.Stop()
	}
	b.Mu.Unlock()
}

func (c *Component) conversationTopicsClearBackoff(key db.AssistantConversationTopicKey) {
	jobKey := conversationTopicJobKey(key)
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	delete(b.Backoff, jobKey)
	b.stopTimerLocked(jobKey)
	b.Mu.Unlock()
}

type conversationTopicRefusal interface {
	error
	RefusalCode() string
}

// conversationTopicHistoryNotReady says whether a history read failed because the runtime has not produced the
// requested generation yet. Organization retries these without treating the board as failed; reads never consult it.
func conversationTopicHistoryNotReady(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	var refusal conversationTopicRefusal
	if errors.As(err, &refusal) && refusal.RefusalCode() == "missing_generation" {
		return true
	}
	if errors.Is(err, durablehistory.ErrGenerationUnavailable) ||
		errors.Is(err, db.ErrConversationHistoryChanged) ||
		errors.Is(err, db.ErrConversationSwitchBusy) {
		return true
	}
	var callErr *rpc.Error
	if errors.As(err, &callErr) {
		if callErr.Code == "missing_generation" {
			return true
		}
		if callErr.Message == i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation") {
			return true
		}
	}
	return false
}

func (c *Component) deferConversationTopicHistoryNotReady(resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, cause error) {
	failures, delay := c.conversationTopicsRecordTransient(resolved.Key, conversationTopicFailureSignature(resolved, snapshot))
	if failures <= conversationTopicNotReadyMaxRetries {
		c.host.Logf("conversation topics: history not ready for %s (retry %d/%d in %s): %v",
			textfmt.Short(resolved.Key.LogicalConversationID), failures, conversationTopicNotReadyMaxRetries, delay, cause)
		c.scheduleConversationTopicRetry(resolved.Key, delay)
		return
	}
	c.host.Logf("conversation topics: history not ready for %s (retry limit %d reached; waiting for next event): %v",
		textfmt.Short(resolved.Key.LogicalConversationID), conversationTopicNotReadyMaxRetries, cause)
}

// deferConversationTopicPaused puts a model request the ai gate put off (connection held or no slot under the cap)
// on the same transient retry path as a not-ready history. A pause is capacity deferral, not a model failure: it must
// never commit an error board or overwrite a healthy one. When the gate supplies a future Until (such as a 30-minute
// quota hold), the retry waits for Until (capped at conversationTopicPausedBackoffMax) instead of burning the retry
// budget inside the pause window; after the retry budget is spent the next event wakes the job.
func (c *Component) deferConversationTopicPaused(resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, paused *ai.PausedError) {
	var minDelay time.Duration
	if paused != nil && !paused.Until.IsZero() {
		minDelay = paused.Until.Sub(c.conversationTopicsNow())
	}
	failures, delay := c.conversationTopicsRecordTransientWithBounds(
		resolved.Key,
		conversationTopicFailureSignature(resolved, snapshot),
		true,
		minDelay,
		conversationTopicPausedBackoffMax,
	)
	if failures <= conversationTopicNotReadyMaxRetries {
		c.host.Logf("conversation topics: model paused for %s (retry %d/%d in %s): %v",
			textfmt.Short(resolved.Key.LogicalConversationID), failures, conversationTopicNotReadyMaxRetries, delay, paused)
		c.scheduleConversationTopicRetry(resolved.Key, delay)
		return
	}
	c.host.Logf("conversation topics: model paused for %s (retry limit %d reached; waiting for next event): %v",
		textfmt.Short(resolved.Key.LogicalConversationID), conversationTopicNotReadyMaxRetries, paused)
}

func (c *Component) generationJobAllowed(manual bool) bool {
	// An owner's explicit refresh is manual. Automatic event passes and their retries are not, and stop while the
	// automatic-organization setting is off.
	return manual || c.host.AutoOn(context.Background())
}

func (c *Component) scheduleConversationTopics(resolved ConversationTopicResolved) {
	c.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.Key.MachineID, id: resolved.Key.LogicalConversationID})
}

func (c *Component) refreshConversationTopics(resolved ConversationTopicResolved) {
	c.conversationTopicsClearBackoff(resolved.Key)
	c.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.Key.MachineID, id: resolved.Key.LogicalConversationID, force: true, manual: true})
}

func (c *Component) enqueueConversationTopicJob(job conversationTopicJob) {
	// Automatic organization has one switch: while it is off no automatic job starts and no automatic organization
	// write is committed. An owner's explicit refresh is manual and still works, because reading and editing a board
	// do not depend on that switch.
	if !c.generationJobAllowed(job.manual) {
		return
	}
	key := job.machine + "\x00" + job.id
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	if b.Running[key] {
		b.Dirty[key] = true
		if job.manual {
			if b.manual == nil {
				b.manual = map[string]bool{}
			}
			b.manual[key] = true
		}
		if job.force {
			if b.Force == nil {
				b.Force = map[string]bool{}
			}
			b.Force[key] = true
		}
		b.Mu.Unlock()
		return
	}
	if b.Running == nil {
		b.Running = map[string]bool{}
	}
	if b.Dirty == nil {
		b.Dirty = map[string]bool{}
	}
	if b.Force == nil {
		b.Force = map[string]bool{}
	}
	if b.manual == nil {
		b.manual = map[string]bool{}
	}
	b.Running[key] = true
	b.manual[key] = job.manual
	b.Mu.Unlock()
	go c.runConversationTopicJob(job)
}

func (c *Component) conversationTopicsDirty(key db.AssistantConversationTopicKey) {
	id := conversationTopicJobKey(key)
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	if b.Running[id] {
		b.Dirty[id] = true
	}
	b.Mu.Unlock()
}

// conversationTopicsItemsArrived lets a new watermark wake the model while retaining the budget for duplicate
// item notifications. During a failed cold start, also give a running job a follow-up pass.
func (c *Component) conversationTopicsItemsArrived(key db.AssistantConversationTopicKey, coldStart bool) {
	id := conversationTopicJobKey(key)
	b := &c.conversationTopicWorkers
	b.Mu.Lock()
	defer b.Mu.Unlock()
	force := b.Backoff[id].watermark == (conversationTopicWatermark{})
	if force {
		delete(b.Backoff, id)
		b.stopTimerLocked(id)
	}
	if coldStart && b.Running[id] {
		b.Dirty[id] = true
		if force {
			if b.Force == nil {
				b.Force = map[string]bool{}
			}
			b.Force[id] = true
		}
	}
}

func (c *Component) runConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	force := job.force
	continuations := 0
	for {
		b := &c.conversationTopicWorkers
		b.Mu.Lock()
		manual := b.manual[key]
		b.Mu.Unlock()
		if runCtx := c.host.RunCtx(); runCtx.Err() != nil || !c.generationJobAllowed(manual) {
			b.Mu.Lock()
			if runCtx.Err() == nil && b.manual[key] {
				delete(b.Dirty, key)
				force = b.Force[key]
				delete(b.Force, key)
				continuations = 0
				b.Mu.Unlock()
				continue
			}
			delete(b.Running, key)
			delete(b.Dirty, key)
			delete(b.Force, key)
			delete(b.manual, key)
			b.Mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		resolved, err := c.resolveConversationTopics(ctx, job.machine, job.id)
		continued := false
		if err == nil {
			continued, err = c.organizeConversationTopicsWithOptions(ctx, resolved, force)
		}
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			c.host.Logf("conversation topics: organization attempt did not commit for %s: %v", textfmt.Short(job.id), err)
		}
		b.Mu.Lock()
		if b.Dirty[key] {
			delete(b.Dirty, key)
			force = b.Force[key]
			delete(b.Force, key)
			continuations = 0
			b.Mu.Unlock()
			continue
		}
		if err == nil && continued && continuations < conversationTopicContinuationPasses {
			continuations++
			force = false
			b.Mu.Unlock()
			continue
		}
		delete(b.Running, key)
		delete(b.Force, key)
		delete(b.manual, key)
		b.Mu.Unlock()
		return
	}
}

func (c *Component) TurnSettled(ctx context.Context, machine, sid string) {
	if !c.host.AutoOn(ctx) {
		return
	}
	if !c.host.HistoryEligible(ctx, machine, sid) {
		return
	}
	resolved, err := c.resolveConversationTopicsEnsuringLogical(ctx, machine, sid)
	if err != nil {
		c.host.Logf("conversation topics: skip %s on %s: %v", textfmt.Short(sid), textfmt.Short(machine), err)
		return
	}
	c.scheduleConversationTopics(resolved)
}

type ConversationTopicMaterial struct {
	ItemID string `json:"item_id"`
	Seq    int    `json:"seq"`
	Role   string `json:"role"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

type ConversationTopicHistory struct {
	Items       []proto.Item                `json:"-"`
	Materials   []ConversationTopicMaterial `json:"-"`
	ThroughID   string                      `json:"-"`
	ThroughSeq  int                         `json:"-"`
	previousSeq int
	incomplete  bool
	hasMoreTail bool
}

func (h ConversationTopicHistory) watermark() conversationTopicWatermark {
	return conversationTopicWatermark{seq: h.ThroughSeq, id: h.ThroughID}
}

func conversationTopicClip(raw string, limit int) (string, bool) {
	if utf8.RuneCountInString(raw) <= limit {
		return raw, false
	}
	runes := []rune(raw)
	return string(runes[:limit]), true
}

func conversationTopicMaterials(items []proto.Item) ([]ConversationTopicMaterial, bool, int) {
	if len(items) == 0 || transcript.CompletedSilentSupervisionRound(items) {
		return nil, false, 0
	}
	toolResults := map[string]proto.Item{}
	for _, item := range items {
		if item.Kind == proto.KindToolResult && item.ToolUseID != "" && (item.Stored == nil || item.Stored.Complete) {
			toolResults[item.ToolUseID] = item
		}
	}
	out := []ConversationTopicMaterial{}
	used, truncated, budgetCutoff := 0, false, 0
	for _, item := range items {
		if item.Stored != nil && !item.Stored.Complete {
			truncated = true
			continue
		}
		var role, kind, text string
		switch item.Kind {
		case proto.KindText:
			if item.Role != "user" && item.Role != "assistant" {
				continue
			}
			role, kind = item.Role, item.Kind
			text = strings.TrimSpace(transcript.StripInjected(item.Text))
		case proto.KindToolUse:
			role, kind = "assistant", item.Kind
			input, clipped := conversationTopicClip(string(item.ToolInput), 500)
			truncated = truncated || clipped
			text = strings.TrimSpace(item.ToolName + " " + input)
			if conversationSendTool(item.ToolName) && item.ToolUseID != "" {
				if res, ok := toolResults[item.ToolUseID]; ok {
					resText := strings.TrimSpace(res.Text)
					if resText != "" {
						resText, resClipped := conversationTopicClip(resText, conversationTopicSendResultRunes)
						truncated = truncated || resClipped
						if res.IsError {
							text += "\nresult(error): " + resText
						} else {
							text += "\nresult: " + resText
						}
					}
				}
			}
		default:
			continue
		}
		if text == "" {
			continue
		}
		text, clipped := conversationTopicClip(text, conversationTopicItemRunes)
		truncated = truncated || clipped || item.FullSize > len(item.Text)
		if used+utf8.RuneCountInString(text) > conversationTopicInputRunes {
			truncated = true
			budgetCutoff = item.Seq
			break
		}
		used += utf8.RuneCountInString(text)
		out = append(out, ConversationTopicMaterial{ItemID: item.ID, Seq: item.Seq, Role: role, Kind: kind, Text: text})
	}
	return out, truncated, budgetCutoff
}

func (h *ConversationTopicHistory) excludeFrom(seq int, previousID string, previousSeq int) {
	h.ThroughID, h.ThroughSeq = previousID, previousSeq
	items := make([]proto.Item, 0, len(h.Items))
	materials := make([]ConversationTopicMaterial, 0, len(h.Materials))
	for _, item := range h.Items {
		if item.Seq >= seq {
			continue
		}
		items = append(items, item)
		if item.Seq > h.ThroughSeq {
			h.ThroughID, h.ThroughSeq = item.ID, item.Seq
		}
	}
	for _, material := range h.Materials {
		if material.Seq < seq {
			materials = append(materials, material)
		}
	}
	h.Items, h.Materials = items, materials
}

func (c *Component) conversationTopicAnchorIntact(ctx context.Context, resolved ConversationTopicResolved, seq int, itemID string) (bool, error) {
	if seq <= 0 || itemID == "" {
		return false, nil
	}
	from, through := seq, seq
	anchor, err := c.host.LogicalHistoryPage(ctx, resolved.Store, resolved.Logical, durablehistory.Params{
		SessionID: resolved.Logical.SessionID, From: &from, Through: &through, LazyImages: true,
	})
	if err != nil {
		return false, err
	}
	if anchor.Partial || anchor.ToSeq == nil || *anchor.ToSeq < seq {
		return false, nil
	}
	for _, item := range anchor.Items {
		if item.Seq == seq && item.ID == itemID {
			return true, nil
		}
	}
	return false, nil
}

func (c *Component) readConversationTopicHistory(ctx context.Context, resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (ConversationTopicHistory, error) {
	return c.readConversationTopicHistoryResolved(ctx, &resolved, snapshot)
}

func (c *Component) readConversationTopicHistoryResolved(ctx context.Context, resolved *ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (ConversationTopicHistory, error) {
	var out ConversationTopicHistory
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		out, err = c.readConversationTopicHistoryOnce(ctx, *resolved, snapshot)
		if !errors.Is(err, db.ErrConversationHistoryChanged) || attempt == 2 {
			return out, err
		}
		latest, reloadErr := resolved.Store.LogicalConversation(ctx, resolved.Logical.MachineID, resolved.Logical.SessionID)
		if reloadErr != nil {
			return out, reloadErr
		}
		if latest == nil || latest.Deleted {
			return out, db.ErrConversationDeleted
		}
		resolved.Logical = latest
	}
	return out, err
}

func (c *Component) readConversationTopicHistoryOnce(ctx context.Context, resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (ConversationTopicHistory, error) {
	out := ConversationTopicHistory{}
	after := 0
	coldStart := snapshot == nil || snapshot.Board.CoveredThroughSeq <= 0 || snapshot.Board.CoveredThroughItemID == ""
	if !coldStart {
		sameGeneration := snapshot.Board.History == resolved.Logical.History &&
			snapshot.Board.Epoch == resolved.Logical.Epoch &&
			snapshot.Board.ProjectionVersion == resolved.Logical.ProjectionVersion
		if sameGeneration {
			after = snapshot.Board.CoveredThroughSeq
			out.ThroughID = snapshot.Board.CoveredThroughItemID
			out.ThroughSeq = after
		} else {
			intact, err := c.conversationTopicAnchorIntact(ctx, resolved, snapshot.Board.CoveredThroughSeq, snapshot.Board.CoveredThroughItemID)
			if err != nil {
				return out, err
			}
			if intact {
				after = snapshot.Board.CoveredThroughSeq
				out.ThroughID = snapshot.Board.CoveredThroughItemID
				out.ThroughSeq = after
			}
		}
	}
	previousID, previousSeq := out.ThroughID, out.ThroughSeq
	out.previousSeq = previousSeq
	if coldStart && after == 0 {
		// Cold-starting a long conversation from sequence 0 wastes passes on weeks-old history before reaching recent turns.
		// Probe the tail once and bound the initial scan to the most recent window when the conversation exceeds it.
		tail, err := c.host.LogicalHistoryPage(ctx, resolved.Store, resolved.Logical, durablehistory.Params{
			SessionID: resolved.Logical.SessionID, Limit: 1, LazyImages: true,
		})
		if err != nil {
			return out, err
		}
		if tail.ToSeq != nil && *tail.ToSeq > conversationTopicInitialWindowSeqs {
			after = *tail.ToSeq - conversationTopicInitialWindowSeqs
		}
	}
	for pageIndex := 0; pageIndex < conversationTopicHistoryPages; pageIndex++ {
		cursor := after
		page, err := c.host.LogicalHistoryPage(ctx, resolved.Store, resolved.Logical, durablehistory.Params{
			SessionID: resolved.Logical.SessionID, After: &cursor, Limit: conversationTopicPageSize, LazyImages: true,
		})
		if err != nil {
			return out, err
		}
		out.incomplete = out.incomplete || page.Partial
		out.Items = append(out.Items, page.Items...)
		for _, item := range page.Items {
			if item.Seq > out.ThroughSeq {
				out.ThroughID, out.ThroughSeq = item.ID, item.Seq
			}
		}
		next := after
		if page.ToSeq != nil {
			next = *page.ToSeq
		}
		if !page.MoreAfter {
			break
		}
		if next <= after || pageIndex == conversationTopicHistoryPages-1 {
			out.incomplete = true
			if next > after {
				out.hasMoreTail = true
			}
			break
		}
		after = next
	}
	materials, clipped, budgetCutoff := conversationTopicMaterials(out.Items)
	out.Materials = materials
	out.incomplete = out.incomplete || clipped
	if budgetCutoff > 0 {
		// Only the prefix actually offered to the model advances the cursor. The excluded tail is read again next time.
		out.hasMoreTail = true
		out.excludeFrom(budgetCutoff, previousID, previousSeq)
	}
	return out, nil
}

type ConversationTopicModelInput struct {
	Current []ModelTopic                `json:"current_topics"`
	New     []ConversationTopicMaterial `json:"new_history"`
}

type ModelTopic = assistantwire.ConversationTopicModelTopic

type ConversationTopicModelResult struct {
	Goal                string       `json:"goal"`
	Topics              []ModelTopic `json:"topics"`
	RemovedTopicIDs     []string     `json:"removed_topic_ids,omitempty"`
	invalidTopicIndices []int
}

// UnmarshalJSON keeps the envelope strict and decodes each proposal separately so a bad field type affects one row.
func (r *ConversationTopicModelResult) UnmarshalJSON(data []byte) error {
	var reply struct {
		Goal            string            `json:"goal"`
		Topics          []json.RawMessage `json:"topics"`
		RemovedTopicIDs []string          `json:"removed_topic_ids"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return err
	}
	*r = ConversationTopicModelResult{Goal: reply.Goal, RemovedTopicIDs: reply.RemovedTopicIDs}
	for i, raw := range reply.Topics {
		var topic ModelTopic
		if err := json.Unmarshal(raw, &topic); err != nil {
			r.invalidTopicIndices = append(r.invalidTopicIndices, i)
			continue
		}
		r.Topics = append(r.Topics, topic)
	}
	return nil
}

// removals ignores a removal that conflicts with a proposal, including a proposal rejected by validation.
// A malformed proposal might be a merge destination, so keep existing rows when any proposal failed to decode.
func (r ConversationTopicModelResult) removals() []string {
	if len(r.invalidTopicIndices) > 0 || len(r.RemovedTopicIDs) == 0 {
		return nil
	}
	proposed := make(map[string]bool, len(r.Topics))
	for _, topic := range r.Topics {
		proposed[strings.TrimSpace(string(topic.ID))] = true
	}
	removed := make([]string, 0, len(r.RemovedTopicIDs))
	for _, id := range r.RemovedTopicIDs {
		if !proposed[strings.TrimSpace(id)] {
			removed = append(removed, id)
		}
	}
	return removed
}

type conversationTopicSourceIndex struct {
	refToCanonical       map[string]string
	canonicalToRef       map[string]string
	historyIDs           map[string]bool
	currentByTopicID     map[string]db.AssistantConversationTopicRow
	currentTopicBySource map[string]string
	currentActiveSources map[string]bool
	segmentSuffix        map[string]string
	segmentSuffixCounts  map[string]int
	materialsBySeq       map[int][]ConversationTopicMaterial
	itemsBySeq           map[int][]proto.Item
	sendToolIDs          map[string]bool
	modelCurrent         []ModelTopic
	modelNew             []ConversationTopicMaterial
}

func newConversationTopicSourceIndex(current []db.AssistantConversationTopicRow, history ConversationTopicHistory) conversationTopicSourceIndex {
	idx := conversationTopicSourceIndex{
		refToCanonical:       make(map[string]string, len(history.Materials)+len(current)),
		canonicalToRef:       make(map[string]string, len(history.Materials)+len(current)),
		historyIDs:           make(map[string]bool, len(history.Items)),
		currentByTopicID:     make(map[string]db.AssistantConversationTopicRow, len(current)),
		currentTopicBySource: make(map[string]string, len(current)),
		currentActiveSources: make(map[string]bool, len(current)),
		segmentSuffix:        map[string]string{},
		segmentSuffixCounts:  map[string]int{},
		materialsBySeq:       map[int][]ConversationTopicMaterial{},
		itemsBySeq:           map[int][]proto.Item{},
		sendToolIDs:          map[string]bool{},
		modelCurrent:         make([]ModelTopic, 0, len(current)),
		modelNew:             make([]ConversationTopicMaterial, 0, len(history.Materials)),
	}
	recordSegmentSuffix := func(canonical string) {
		_, raw, ok := proto.ParseSegmentItemID(canonical)
		if !ok || raw == "" {
			return
		}
		if prev, exists := idx.segmentSuffix[raw]; exists && prev == canonical {
			return
		}
		idx.segmentSuffixCounts[raw]++
		if idx.segmentSuffixCounts[raw] == 1 {
			idx.segmentSuffix[raw] = canonical
		} else {
			delete(idx.segmentSuffix, raw)
		}
	}
	for _, item := range history.Items {
		if item.ID != "" {
			idx.historyIDs[item.ID] = true
			recordSegmentSuffix(item.ID)
			if item.Kind == proto.KindToolUse && conversationSendTool(item.ToolName) {
				idx.sendToolIDs[item.ID] = true
			}
		}
		if item.Seq > 0 {
			idx.itemsBySeq[item.Seq] = append(idx.itemsBySeq[item.Seq], item)
		}
	}
	for i, material := range history.Materials {
		ref := fmt.Sprintf("m%d", i+1)
		if material.ItemID != "" {
			idx.refToCanonical[ref] = material.ItemID
			if _, exists := idx.canonicalToRef[material.ItemID]; !exists {
				idx.canonicalToRef[material.ItemID] = ref
			}
			recordSegmentSuffix(material.ItemID)
		}
		if material.Seq > 0 {
			idx.materialsBySeq[material.Seq] = append(idx.materialsBySeq[material.Seq], material)
		}
		encoded := material
		encoded.ItemID = ref
		idx.modelNew = append(idx.modelNew, encoded)
	}
	currentRefNum := 0
	for _, row := range current {
		idx.currentByTopicID[row.ID] = row
		if row.SourceItemID != "" {
			if _, exists := idx.currentTopicBySource[row.SourceItemID]; !exists {
				idx.currentTopicBySource[row.SourceItemID] = row.ID
			}
		}
		if row.DeletedAt != nil {
			continue
		}
		sourceRef := ""
		if row.SourceItemID != "" {
			idx.currentActiveSources[row.SourceItemID] = true
			recordSegmentSuffix(row.SourceItemID)
			if existingRef, ok := idx.canonicalToRef[row.SourceItemID]; ok {
				sourceRef = existingRef
			} else {
				currentRefNum++
				sourceRef = fmt.Sprintf("c%d", currentRefNum)
				idx.refToCanonical[sourceRef] = row.SourceItemID
				idx.canonicalToRef[row.SourceItemID] = sourceRef
			}
		}
		idx.modelCurrent = append(idx.modelCurrent, ModelTopic{
			ID:                   assistantwire.ConversationTopicID(row.ID),
			Title:                row.Title,
			Status:               assistantwire.ConversationTopicStatus(row.Status),
			Resolution:           row.Resolution,
			TodoID:               wireids.TodoID(row.TodoID),
			TargetConversationID: wireids.ConversationID(row.TargetConversationID),
			SourceItemID:         assistantwire.ConversationItemID(sourceRef),
			UserOverride:         row.UserOverride,
		})
	}
	return idx
}

func (idx conversationTopicSourceIndex) NonWritableExisting(topicID assistantwire.ConversationTopicID) bool {
	if topicID == "" {
		return false
	}
	existing, ok := idx.currentByTopicID[string(topicID)]
	return ok && conversationtopicsadapt.CheckAutomaticWritable(conversationTopicRecord(existing)) != nil
}

func (idx conversationTopicSourceIndex) ExistingSource(source assistantwire.ConversationItemID) (assistantwire.ConversationTopicID, bool) {
	id, ok := idx.currentTopicBySource[string(source)]
	return assistantwire.ConversationTopicID(id), ok
}

func (idx conversationTopicSourceIndex) CurrentTopics() map[string]db.AssistantConversationTopicRow {
	return idx.currentByTopicID
}

// Resolve maps a model-provided source_item_id back to a real canonical item ID in this pass or on the current board.
// Short per-pass refs ("m1", "c1") are the primary contract; full canonical IDs, unique unprefixed segment item IDs,
// and bare logical sequence numbers are accepted for backward compatibility. Unknown IDs fail closed.
func (idx conversationTopicSourceIndex) Resolve(candidate ModelTopic) (string, bool) {
	raw := strings.TrimSpace(string(candidate.SourceItemID))
	if raw == "" {
		if candidate.ID != "" {
			if existing, ok := idx.currentByTopicID[string(candidate.ID)]; ok && existing.SourceItemID != "" {
				return existing.SourceItemID, true
			}
		}
		return "", false
	}
	if canonical, ok := idx.refToCanonical[raw]; ok && canonical != "" {
		return canonical, true
	}
	if idx.historyIDs[raw] || idx.currentActiveSources[raw] {
		return raw, true
	}
	if candidate.ID != "" {
		if existing, ok := idx.currentByTopicID[string(candidate.ID)]; ok && existing.SourceItemID == raw {
			return raw, true
		}
	} else if _, ok := idx.currentTopicBySource[raw]; ok {
		return raw, true
	}
	if canonical, ok := idx.segmentSuffix[raw]; ok && canonical != "" {
		return canonical, true
	}
	if seq, err := strconv.Atoi(raw); err == nil && seq > 0 {
		if mats := idx.materialsBySeq[seq]; len(mats) == 1 {
			return mats[0].ItemID, true
		} else if len(mats) > 1 {
			if strings.TrimSpace(string(candidate.TargetConversationID)) != "" || candidate.Status == "handed_off" {
				matched := ""
				count := 0
				for _, m := range mats {
					if idx.sendToolIDs[m.ItemID] {
						matched = m.ItemID
						count++
					}
				}
				if count == 1 {
					return matched, true
				}
			}
			return mats[0].ItemID, true
		}
		if items := idx.itemsBySeq[seq]; len(items) == 1 && items[0].ID != "" {
			return items[0].ID, true
		}
	}
	return "", false
}

// sanitizeConversationTopicProposals is this package's adapter for topicprogress's bounded sanitizer.
func (c *Component) sanitizeConversationTopicProposals(ctx context.Context, resolved ConversationTopicResolved,
	sourceIdx conversationTopicSourceIndex, history ConversationTopicHistory, rawTopics []ModelTopic, now time.Time) (
	[]db.AssistantConversationTopicRow, assistantwire.ConversationTopicFailure, error) {
	return topicprogress.Sanitize(ctx, resolved.Key.LogicalConversationID, sourceIdx, history.Items, sourceIdx.historyIDs, rawTopics, now,
		func(ctx context.Context, target, source string, items []proto.Item) string {
			return c.normalizeConversationTopicTarget(ctx, resolved, target, source, items)
		}, c.host.Logf)
}

func conversationTopicModelFailure(err error) assistantwire.ConversationTopicFailure {
	if errors.Is(err, ai.ErrTruncated) {
		return assistantwire.ConversationTopicModelTruncated
	}
	return assistantwire.ConversationTopicModelError
}

func (c *Component) conversationTopicModel() JSONModel {
	if c.conversationTopicJSON != nil {
		return c.conversationTopicJSON
	}
	return c.host.KnowledgeModel()
}

func (c *Component) organizeConversationTopics(ctx context.Context, resolved ConversationTopicResolved) error {
	_, err := c.organizeConversationTopicsWithOptions(ctx, resolved, false)
	return err
}

func (c *Component) organizeConversationTopicsWithOptions(ctx context.Context, resolved ConversationTopicResolved, force bool) (bool, error) {
	snapshot, err := resolved.Store.AssistantConversationTopics(ctx, resolved.Key)
	if err != nil {
		return false, err
	}
	if c.conversationTopicsBackoffActive(resolved.Key, conversationTopicFailureSignature(resolved, snapshot), snapshot, force, nil) {
		return false, nil
	}
	history, err := c.readConversationTopicHistoryResolved(ctx, &resolved, snapshot)
	if err != nil {
		if durablehistory.IsConversationDeleted(err) {
			c.conversationTopicsClearBackoff(resolved.Key)
			return false, nil
		}
		if conversationTopicHistoryNotReady(ctx, err) {
			c.deferConversationTopicHistoryNotReady(resolved, snapshot, err)
			return false, nil
		}
		return false, c.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReadHistoryFailed, err, conversationTopicWatermark{})
	}
	if c.conversationTopicsBackoffActive(resolved.Key, conversationTopicFailureSignature(resolved, snapshot), snapshot, false, &history) {
		return false, nil
	}
	if len(history.Items) == 0 && snapshot == nil {
		return false, nil
	}
	if len(history.Items) == 0 && snapshot != nil && snapshot.Board.Freshness == "fresh" &&
		snapshot.Board.History == resolved.Logical.History && snapshot.Board.Epoch == resolved.Logical.Epoch &&
		snapshot.Board.ProjectionVersion == resolved.Logical.ProjectionVersion {
		return false, nil
	}
	if len(history.Materials) == 0 && snapshot == nil {
		return false, nil // greetings and silent supervision do not create an empty board
	}
	expected := int64(0)
	goal := ""
	var current []db.AssistantConversationTopicRow
	if snapshot != nil {
		expected, goal, current = snapshot.Board.Version, snapshot.Board.Goal, snapshot.Topics
	}
	proposed := []db.AssistantConversationTopicRow{}
	var removedIDs []string
	if len(history.Materials) > 0 {
		sourceIdx := newConversationTopicSourceIndex(current, history)
		input, err := json.Marshal(ConversationTopicModelInput{Current: sourceIdx.modelCurrent, New: sourceIdx.modelNew})
		if err != nil {
			return false, err
		}
		var result ConversationTopicModelResult
		system := prompts.RenderConversationTopicOrganization(prompts.ConversationTopicOrganization{Language: answerlang.Of(c.host.Hello(ctx).Locale), ProgressLimit: assistantwire.ConversationTopicOrganizerProseTopicsMax})
		req := ai.Request{
			System:          system,
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: string(input)}},
			MaxTokens:       conversationTopicMaxTokens,
			DisableThinking: true,
			BoundOutput:     true,
		}
		if err := c.conversationTopicModel().JSONRequest(ctx, req, &result); err != nil {
			// A gate pause (held connection or a slot wait that outlasted this attempt's deadline) is a deferral:
			// retry on the transient path and never write an error board, including on a cold start.
			var paused *ai.PausedError
			if errors.As(err, &paused) {
				c.deferConversationTopicPaused(resolved, snapshot, paused)
				return false, nil
			}
			return false, c.commitConversationTopicFailure(ctx, resolved, snapshot, conversationTopicModelFailure(err), err, history.watermark())
		}
		if strings.TrimSpace(result.Goal) != "" {
			goal = strings.TrimSpace(result.Goal)
		}
		for _, index := range result.invalidTopicIndices {
			c.host.Logf("conversation topics: skipping malformed proposal for %s at index %d: invalid JSON type",
				textfmt.Short(resolved.Key.LogicalConversationID), index)
		}
		if snapshot == nil && len(result.Topics) == 0 && len(result.invalidTopicIndices) == 0 {
			c.conversationTopicsClearBackoff(resolved.Key)
			return false, nil
		}
		removedIDs = result.removals()
		now := time.Now().UTC()
		var failCode assistantwire.ConversationTopicFailure
		proposed, failCode, err = c.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, result.Topics, now)
		if err != nil {
			return false, c.commitConversationTopicFailure(ctx, resolved, snapshot, failCode, err, history.watermark())
		}
		if len(proposed) == 0 && len(result.invalidTopicIndices) > 0 {
			return false, c.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReconcileFailed,
				errors.New("no valid topic proposals after decoding"), history.watermark())
		}
	}
	evidence := map[string]string{}
	for _, candidate := range proposed {
		evidence[candidate.ID] = c.conversationTopicProofFromItems(ctx, resolved, snapshot, candidate, history.Items)
	}
	reconciled, err := reconcileConversationTopicsWithRemovals(current, proposed, removedIDs, evidence)
	if err != nil {
		return false, c.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReconcileFailed, err, history.watermark())
	}
	reconciled.Topics = topicprogress.AttachProgress(current, proposed, reconciled.Topics)
	freshness, err := conversationtopicsadapt.OrganizationFreshness("complete")
	if history.ThroughID == "" || history.ThroughSeq <= 0 {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	} else if history.incomplete {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	}
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.Key.LogicalConversationID,
		MachineID: resolved.Key.MachineID, Space: resolved.Key.Space, Goal: goal, CoveredThroughItemID: history.ThroughID,
		CoveredThroughSeq: history.ThroughSeq, History: resolved.Logical.History, Epoch: resolved.Logical.Epoch,
		ProjectionVersion: resolved.Logical.ProjectionVersion, Freshness: freshness.Freshness, UpdatedAt: now}
	if err := conversationtopicsadapt.AutomaticBoard(conversationtopicsadapt.Record{MachineID: board.MachineID, Space: board.Space,
		LogicalConversationID: board.LogicalConversationID, Goal: board.Goal, CoveredThroughItemID: board.CoveredThroughItemID,
		CoveredThroughSeq: board.CoveredThroughSeq, History: board.History, Epoch: board.Epoch, ProjectionVersion: board.ProjectionVersion,
		Freshness: board.Freshness, UpdatedAt: board.UpdatedAt}); err != nil {
		return false, c.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicBoardInvalid, err, history.watermark())
	}
	topicprogress.Enrich(ctx, history.Items, reconciled.Topics, board, c.host.TodoJourney)
	updated, err := topicprogress.Apply(ctx, resolved.Store, resolved.Key, expected, board, reconciled.Topics, reconciled.pruned...)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		c.conversationTopicsDirty(resolved.Key)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.conversationTopicsClearBackoff(resolved.Key)
	c.conversationTopicsChanged(resolved.Key, updated.Board.Version)
	return freshness.Freshness == "incomplete" && history.hasMoreTail && history.ThroughSeq > history.previousSeq, nil
}

func (c *Component) commitConversationTopicFailure(ctx context.Context, resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, code assistantwire.ConversationTopicFailure, cause error, watermark conversationTopicWatermark) error {
	if code == "" {
		code = assistantwire.ConversationTopicOrganizationFailed
	}
	var minDelay time.Duration
	var pinnedLimit bool
	if errors.Is(cause, db.ErrAssistantConversationTopicLimit) {
		minDelay = conversationTopicErrorBackoffMax
		pinnedLimit = snapshot != nil && conversationTopicsAllUserOverridesAtLimit(snapshot.Topics)
	}
	failures, delay := c.conversationTopicsRecordError(resolved.Key, conversationTopicFailureSignature(resolved, snapshot), minDelay, pinnedLimit, watermark)
	conversation := textfmt.Short(resolved.Key.LogicalConversationID)
	modelPass := !pinnedLimit && watermark != (conversationTopicWatermark{})
	switch {
	case !modelPass:
		c.host.Logf("conversation topics: %s failed for %s (backoff %s): %v", code, conversation, delay, cause)
	case failures >= conversationTopicMaxFailures:
		c.host.Logf("conversation topics: %s failed for %s (stopping after %d failures on this source revision): %v", code, conversation, failures, cause)
	default:
		c.host.Logf("conversation topics: %s failed for %s (failure %d/%d, retry in %s): %v",
			code, conversation, failures, conversationTopicMaxFailures, delay, cause)
	}
	expected := int64(0)
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.Key.LogicalConversationID,
		MachineID: resolved.Key.MachineID, Space: resolved.Key.Space, History: resolved.Logical.History,
		Epoch: resolved.Logical.Epoch, ProjectionVersion: resolved.Logical.ProjectionVersion,
		Freshness: "error", LastError: string(code), UpdatedAt: time.Now().UTC()}
	if snapshot != nil {
		expected = snapshot.Board.Version
		board.Goal = snapshot.Board.Goal
		board.CoveredThroughItemID = snapshot.Board.CoveredThroughItemID
		board.CoveredThroughSeq = snapshot.Board.CoveredThroughSeq
		board.History = snapshot.Board.History
		board.Epoch = snapshot.Board.Epoch
		board.ProjectionVersion = snapshot.Board.ProjectionVersion
	}
	// The caller's context is the job's three-minute timeout and can already be expired when a real model deadline
	// triggers this commit; the failure board must still persist. Detach from that deadline and give the write its
	// own short budget, while the service run context still cancels it promptly on shutdown.
	if runCtx := c.host.RunCtx(); runCtx != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
	}
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), conversationTopicFailureWriteTimeout)
	defer cancelWrite()
	if runCtx := c.host.RunCtx(); runCtx != nil {
		stopShutdownCancel := context.AfterFunc(runCtx, cancelWrite)
		defer stopShutdownCancel()
	}
	updated, err := resolved.Store.ApplyAssistantConversationTopicsAutomatic(writeCtx, resolved.Key, expected, board, nil)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		// An item notification can change the board version without changing the model input.
		// Recheck the source on the follow-up pass before discarding its retry count.
		if !modelPass {
			c.conversationTopicsClearBackoff(resolved.Key)
		}
		c.conversationTopicsDirty(resolved.Key)
	} else if err != nil {
		return err
	} else {
		c.conversationTopicsChanged(resolved.Key, updated.Board.Version)
	}
	if modelPass && failures < conversationTopicMaxFailures {
		c.scheduleConversationTopicRetry(resolved.Key, delay)
	}
	return nil
}
