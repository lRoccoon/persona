package assistant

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
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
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
	conversationTopicNotReadyBackoffBase = 5 * time.Second
	conversationTopicNotReadyBackoffMax  = 5 * time.Minute
	conversationTopicPausedBackoffMax    = 24 * time.Hour
	conversationTopicNotReadyMaxRetries  = 5
	// conversationTopicFailureWriteTimeout bounds the detached failure-board write. The organizer context has a
	// three-minute deadline and may already be expired when a real model deadline lands, so the failure commit must
	// not inherit that expired context.
	conversationTopicFailureWriteTimeout = 5 * time.Second
)

type conversationTopicJSONModel interface {
	JSONRequest(context.Context, ai.Request, any) error
}

type conversationTopicBackoff struct {
	signature   string
	failures    int
	until       time.Time
	transient   bool
	paused      bool
	pinnedLimit bool
}

type conversationTopicWorkerBook struct {
	mu       sync.Mutex
	now      func() time.Time
	after    func(time.Duration, func()) *time.Timer
	running  map[string]bool
	dirty    map[string]bool
	force    map[string]bool
	backoff  map[string]conversationTopicBackoff
	timers   map[string]*time.Timer
	timerGen map[string]uint64
}

type conversationTopicJob struct {
	machine string
	id      string
	force   bool
}

func conversationTopicJobKey(key db.AssistantConversationTopicKey) string {
	return key.MachineID + "\x00" + key.LogicalConversationID
}

func (s *Service) conversationTopicsNow() time.Time {
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	nowFn := b.now
	b.mu.Unlock()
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

func conversationTopicFailureSignature(resolved conversationTopicResolved, snapshot *db.AssistantConversationTopicSnapshot) string {
	coveredSeq, coveredID := 0, ""
	if snapshot != nil {
		coveredSeq = snapshot.Board.CoveredThroughSeq
		coveredID = snapshot.Board.CoveredThroughItemID
	}
	return fmt.Sprintf("%s\x00%d\x00%d\x00%d\x00%s",
		resolved.logical.History, resolved.logical.Epoch, resolved.logical.ProjectionVersion, coveredSeq, coveredID)
}

func (b *conversationTopicWorkerBook) stopTimerLocked(jobKey string) {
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

func (s *Service) conversationTopicsBackoffActive(key db.AssistantConversationTopicKey, signature string, snapshot *db.AssistantConversationTopicSnapshot, force bool) bool {
	jobKey := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	if force {
		b.mu.Lock()
		delete(b.backoff, jobKey)
		b.stopTimerLocked(jobKey)
		b.mu.Unlock()
		return false
	}
	now := s.conversationTopicsNow()
	b.mu.Lock()
	entry, ok := b.backoff[jobKey]
	b.mu.Unlock()
	if !ok || entry.failures <= 0 || !now.Before(entry.until) {
		return false
	}
	if entry.pinnedLimit {
		return snapshot != nil && snapshot.Board.Freshness == "error" && conversationTopicsAllUserOverridesAtLimit(snapshot.Topics)
	}
	if entry.signature != signature {
		return false
	}
	if !entry.transient && (snapshot == nil || snapshot.Board.Freshness != "error") {
		return false
	}
	return true
}

func (s *Service) conversationTopicsRecordError(key db.AssistantConversationTopicKey, signature string, minDelay time.Duration, pinnedLimit bool) time.Duration {
	jobKey := conversationTopicJobKey(key)
	now := s.conversationTopicsNow()
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.backoff == nil {
		b.backoff = map[string]conversationTopicBackoff{}
	}
	b.stopTimerLocked(jobKey)
	entry := b.backoff[jobKey]
	if !entry.transient && (entry.signature == signature || (pinnedLimit && entry.pinnedLimit)) {
		entry.failures++
		entry.signature = signature
		entry.pinnedLimit = pinnedLimit
	} else {
		entry.signature = signature
		entry.failures = 1
		entry.transient = false
		entry.paused = false
		entry.pinnedLimit = pinnedLimit
	}
	delay := conversationTopicBackoffDelay(entry.failures)
	if minDelay > delay {
		delay = minDelay
	}
	entry.until = now.Add(delay)
	b.backoff[jobKey] = entry
	b.mu.Unlock()
	return delay
}

func (s *Service) conversationTopicsRecordTransient(key db.AssistantConversationTopicKey, signature string) (int, time.Duration) {
	return s.conversationTopicsRecordTransientWithBounds(key, signature, false, 0, conversationTopicNotReadyBackoffMax)
}

func (s *Service) conversationTopicsRecordTransientWithBounds(key db.AssistantConversationTopicKey, signature string, paused bool, minDelay, maxDelay time.Duration) (int, time.Duration) {
	jobKey := conversationTopicJobKey(key)
	now := s.conversationTopicsNow()
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.backoff == nil {
		b.backoff = map[string]conversationTopicBackoff{}
	}
	entry := b.backoff[jobKey]
	if entry.signature == signature && entry.transient && entry.paused == paused {
		entry.failures++
	} else {
		entry.signature = signature
		entry.failures = 1
		entry.transient = true
		entry.paused = paused
		entry.pinnedLimit = false
	}
	delay := conversationTopicNotReadyDelay(entry.failures)
	if minDelay > delay {
		delay = minDelay
	}
	if maxDelay > 0 && delay > maxDelay {
		delay = maxDelay
	}
	entry.until = now.Add(delay)
	b.backoff[jobKey] = entry
	failures := entry.failures
	b.mu.Unlock()
	return failures, delay
}

func (s *Service) scheduleConversationTopicRetry(key db.AssistantConversationTopicKey, delay time.Duration) {
	if s.runCtx().Err() != nil {
		return
	}
	jobKey := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	b.stopTimerLocked(jobKey)
	gen := b.timerGen[jobKey]
	afterFn := b.after
	if afterFn == nil {
		afterFn = time.AfterFunc
	}
	b.mu.Unlock()

	timer := afterFn(delay, func() {
		b.mu.Lock()
		if b.timerGen[jobKey] != gen {
			b.mu.Unlock()
			return
		}
		delete(b.timers, jobKey)
		if entry, ok := b.backoff[jobKey]; ok && entry.transient {
			// The scheduled retry is due now; clear the hold timestamp while keeping failures so another miss escalates.
			entry.until = time.Time{}
			b.backoff[jobKey] = entry
		}
		b.mu.Unlock()
		if s.runCtx().Err() != nil {
			return
		}
		s.enqueueConversationTopicJob(conversationTopicJob{machine: key.MachineID, id: key.LogicalConversationID})
	})
	if timer == nil {
		return
	}
	b.mu.Lock()
	if b.timerGen[jobKey] == gen && s.runCtx().Err() == nil {
		if b.timers == nil {
			b.timers = map[string]*time.Timer{}
		}
		b.timers[jobKey] = timer
	} else {
		timer.Stop()
	}
	b.mu.Unlock()
}

func (s *Service) conversationTopicsClearBackoff(key db.AssistantConversationTopicKey) {
	jobKey := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	delete(b.backoff, jobKey)
	b.stopTimerLocked(jobKey)
	b.mu.Unlock()
}

func isConversationTopicHistoryNotReady(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if isLogicalRefusal(err, "missing_generation") ||
		errors.Is(err, errHistoryGenerationUnavailable) ||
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

func (s *Service) deferConversationTopicHistoryNotReady(resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, cause error) {
	failures, delay := s.conversationTopicsRecordTransient(resolved.key, conversationTopicFailureSignature(resolved, snapshot))
	if failures <= conversationTopicNotReadyMaxRetries {
		s.logf("conversation topics: history not ready for %s (retry %d/%d in %s): %v",
			short(resolved.key.LogicalConversationID), failures, conversationTopicNotReadyMaxRetries, delay, cause)
		s.scheduleConversationTopicRetry(resolved.key, delay)
		return
	}
	s.logf("conversation topics: history not ready for %s (retry limit %d reached; waiting for next event): %v",
		short(resolved.key.LogicalConversationID), conversationTopicNotReadyMaxRetries, cause)
}

// deferConversationTopicPaused puts a model request the ai gate put off (connection held or no slot under the cap)
// on the same transient retry path as a not-ready history. A pause is capacity deferral, not a model failure: it must
// never commit an error board or overwrite a healthy one. When the gate supplies a future Until (such as a 30-minute
// quota hold), the retry waits for Until (capped at conversationTopicPausedBackoffMax) instead of burning the retry
// budget inside the pause window; after the retry budget is spent the next event wakes the job.
func (s *Service) deferConversationTopicPaused(resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, paused *ai.PausedError) {
	var minDelay time.Duration
	if paused != nil && !paused.Until.IsZero() {
		minDelay = paused.Until.Sub(s.conversationTopicsNow())
	}
	failures, delay := s.conversationTopicsRecordTransientWithBounds(
		resolved.key,
		conversationTopicFailureSignature(resolved, snapshot),
		true,
		minDelay,
		conversationTopicPausedBackoffMax,
	)
	if failures <= conversationTopicNotReadyMaxRetries {
		s.logf("conversation topics: model paused for %s (retry %d/%d in %s): %v",
			short(resolved.key.LogicalConversationID), failures, conversationTopicNotReadyMaxRetries, delay, paused)
		s.scheduleConversationTopicRetry(resolved.key, delay)
		return
	}
	s.logf("conversation topics: model paused for %s (retry limit %d reached; waiting for next event): %v",
		short(resolved.key.LogicalConversationID), conversationTopicNotReadyMaxRetries, paused)
}

func (s *Service) scheduleConversationTopics(resolved conversationTopicResolved) {
	s.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.key.MachineID, id: resolved.key.LogicalConversationID})
}

func (s *Service) refreshConversationTopics(resolved conversationTopicResolved) {
	s.conversationTopicsClearBackoff(resolved.key)
	s.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.key.MachineID, id: resolved.key.LogicalConversationID, force: true})
}

func (s *Service) enqueueConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.running[key] {
		b.dirty[key] = true
		if job.force {
			if b.force == nil {
				b.force = map[string]bool{}
			}
			b.force[key] = true
		}
		b.mu.Unlock()
		return
	}
	if b.running == nil {
		b.running = map[string]bool{}
	}
	if b.dirty == nil {
		b.dirty = map[string]bool{}
	}
	if b.force == nil {
		b.force = map[string]bool{}
	}
	b.running[key] = true
	b.mu.Unlock()
	go s.runConversationTopicJob(job)
}

func (s *Service) conversationTopicsDirty(key db.AssistantConversationTopicKey) {
	id := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.running[id] {
		b.dirty[id] = true
	}
	b.mu.Unlock()
}

// conversationTopicsClearBackoffAndDirtyForce atomically clears any existing backoff/timer and, if a worker is
// currently running, marks it dirty+force under the same lock so an exiting worker cannot slip a new backoff in
// between clearing backoff and checking running.
func (s *Service) conversationTopicsClearBackoffAndDirtyForce(key db.AssistantConversationTopicKey) {
	id := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	delete(b.backoff, id)
	b.stopTimerLocked(id)
	if b.running[id] {
		b.dirty[id] = true
		if b.force == nil {
			b.force = map[string]bool{}
		}
		b.force[id] = true
	}
	b.mu.Unlock()
}

func (s *Service) runConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	force := job.force
	continuations := 0
	for {
		if runCtx := s.runCtx(); runCtx.Err() != nil {
			b := &s.conversationTopicWorkers
			b.mu.Lock()
			delete(b.running, key)
			delete(b.dirty, key)
			delete(b.force, key)
			b.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		resolved, err := s.resolveConversationTopics(ctx, job.machine, job.id)
		continued := false
		if err == nil {
			continued, err = s.organizeConversationTopicsWithOptions(ctx, resolved, force)
		}
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			s.logf("conversation topics: organization attempt did not commit for %s: %v", short(job.id), err)
		}
		b := &s.conversationTopicWorkers
		b.mu.Lock()
		if b.dirty[key] {
			delete(b.dirty, key)
			force = b.force[key]
			delete(b.force, key)
			continuations = 0
			b.mu.Unlock()
			continue
		}
		if err == nil && continued && continuations < conversationTopicContinuationPasses {
			continuations++
			force = false
			b.mu.Unlock()
			continue
		}
		delete(b.running, key)
		delete(b.force, key)
		b.mu.Unlock()
		return
	}
}

func (s *Service) conversationTopicsTurnSettled(ctx context.Context, machine, sid string) {
	if !s.conversationTopicsAutoOn(ctx) {
		return
	}
	if !s.historyEligible(ctx, machine, sid) {
		return
	}
	resolved, err := s.resolveConversationTopicsEnsuringLogical(ctx, machine, sid)
	if err != nil {
		s.logf("conversation topics: skip %s on %s: %v", short(sid), short(machine), err)
		return
	}
	s.scheduleConversationTopics(resolved)
}

type conversationTopicMaterial struct {
	ItemID string `json:"item_id"`
	Seq    int    `json:"seq"`
	Role   string `json:"role"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

type conversationTopicHistory struct {
	items       []proto.Item
	materials   []conversationTopicMaterial
	throughID   string
	throughSeq  int
	previousSeq int
	incomplete  bool
	hasMoreTail bool
}

func conversationTopicClip(raw string, limit int) (string, bool) {
	if utf8.RuneCountInString(raw) <= limit {
		return raw, false
	}
	runes := []rune(raw)
	return string(runes[:limit]), true
}

func conversationTopicMaterials(items []proto.Item) ([]conversationTopicMaterial, bool, int) {
	if len(items) == 0 || transcript.CompletedSilentSupervisionRound(items) {
		return nil, false, 0
	}
	toolResults := map[string]proto.Item{}
	for _, item := range items {
		if item.Kind == proto.KindToolResult && item.ToolUseID != "" && (item.Stored == nil || item.Stored.Complete) {
			toolResults[item.ToolUseID] = item
		}
	}
	out := []conversationTopicMaterial{}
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
		out = append(out, conversationTopicMaterial{ItemID: item.ID, Seq: item.Seq, Role: role, Kind: kind, Text: text})
	}
	return out, truncated, budgetCutoff
}

func (h *conversationTopicHistory) excludeFrom(seq int, previousID string, previousSeq int) {
	h.throughID, h.throughSeq = previousID, previousSeq
	items := make([]proto.Item, 0, len(h.items))
	materials := make([]conversationTopicMaterial, 0, len(h.materials))
	for _, item := range h.items {
		if item.Seq >= seq {
			continue
		}
		items = append(items, item)
		if item.Seq > h.throughSeq {
			h.throughID, h.throughSeq = item.ID, item.Seq
		}
	}
	for _, material := range h.materials {
		if material.Seq < seq {
			materials = append(materials, material)
		}
	}
	h.items, h.materials = items, materials
}

func (s *Service) conversationTopicAnchorIntact(ctx context.Context, resolved conversationTopicResolved, seq int, itemID string) (bool, error) {
	if seq <= 0 || itemID == "" {
		return false, nil
	}
	from, through := seq, seq
	anchor, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{
		SessionID: resolved.logical.SessionID, From: &from, Through: &through, LazyImages: true,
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

func (s *Service) readConversationTopicHistory(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	return s.readConversationTopicHistoryResolved(ctx, &resolved, snapshot)
}

func (s *Service) readConversationTopicHistoryResolved(ctx context.Context, resolved *conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	var out conversationTopicHistory
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		out, err = s.readConversationTopicHistoryOnce(ctx, *resolved, snapshot)
		if !errors.Is(err, db.ErrConversationHistoryChanged) || attempt == 2 {
			return out, err
		}
		latest, reloadErr := resolved.store.LogicalConversation(ctx, resolved.logical.MachineID, resolved.logical.SessionID)
		if reloadErr != nil {
			return out, reloadErr
		}
		if latest == nil || latest.Deleted {
			return out, db.ErrConversationDeleted
		}
		resolved.logical = latest
	}
	return out, err
}

func (s *Service) readConversationTopicHistoryOnce(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	out := conversationTopicHistory{}
	after := 0
	coldStart := snapshot == nil || snapshot.Board.CoveredThroughSeq <= 0 || snapshot.Board.CoveredThroughItemID == ""
	if !coldStart {
		sameGeneration := snapshot.Board.History == resolved.logical.History &&
			snapshot.Board.Epoch == resolved.logical.Epoch &&
			snapshot.Board.ProjectionVersion == resolved.logical.ProjectionVersion
		if sameGeneration {
			after = snapshot.Board.CoveredThroughSeq
			out.throughID = snapshot.Board.CoveredThroughItemID
			out.throughSeq = after
		} else {
			intact, err := s.conversationTopicAnchorIntact(ctx, resolved, snapshot.Board.CoveredThroughSeq, snapshot.Board.CoveredThroughItemID)
			if err != nil {
				return out, err
			}
			if intact {
				after = snapshot.Board.CoveredThroughSeq
				out.throughID = snapshot.Board.CoveredThroughItemID
				out.throughSeq = after
			}
		}
	}
	previousID, previousSeq := out.throughID, out.throughSeq
	out.previousSeq = previousSeq
	if coldStart && after == 0 {
		// Cold-starting a long conversation from sequence 0 wastes passes on weeks-old history before reaching recent turns.
		// Probe the tail once and bound the initial scan to the most recent window when the conversation exceeds it.
		tail, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{
			SessionID: resolved.logical.SessionID, Limit: 1, LazyImages: true,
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
		page, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{
			SessionID: resolved.logical.SessionID, After: &cursor, Limit: conversationTopicPageSize, LazyImages: true,
		})
		if err != nil {
			return out, err
		}
		out.incomplete = out.incomplete || page.Partial
		out.items = append(out.items, page.Items...)
		for _, item := range page.Items {
			if item.Seq > out.throughSeq {
				out.throughID, out.throughSeq = item.ID, item.Seq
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
	materials, clipped, budgetCutoff := conversationTopicMaterials(out.items)
	out.materials = materials
	out.incomplete = out.incomplete || clipped
	if budgetCutoff > 0 {
		// Only the prefix actually offered to the model advances the cursor. The excluded tail is read again next time.
		out.hasMoreTail = true
		out.excludeFrom(budgetCutoff, previousID, previousSeq)
	}
	return out, nil
}

type conversationTopicModelInput struct {
	Current []conversationTopicModelTopic `json:"current_topics"`
	New     []conversationTopicMaterial   `json:"new_history"`
}

type conversationTopicModelTopic = assistantwire.ConversationTopicModelTopic

type conversationTopicModelResult struct {
	Goal            string                        `json:"goal"`
	Topics          []conversationTopicModelTopic `json:"topics"`
	RemovedTopicIDs []string                      `json:"removed_topic_ids,omitempty"`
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
	materialsBySeq       map[int][]conversationTopicMaterial
	itemsBySeq           map[int][]proto.Item
	sendToolIDs          map[string]bool
	modelCurrent         []conversationTopicModelTopic
	modelNew             []conversationTopicMaterial
}

func newConversationTopicSourceIndex(current []db.AssistantConversationTopicRow, history conversationTopicHistory) conversationTopicSourceIndex {
	idx := conversationTopicSourceIndex{
		refToCanonical:       make(map[string]string, len(history.materials)+len(current)),
		canonicalToRef:       make(map[string]string, len(history.materials)+len(current)),
		historyIDs:           make(map[string]bool, len(history.items)),
		currentByTopicID:     make(map[string]db.AssistantConversationTopicRow, len(current)),
		currentTopicBySource: make(map[string]string, len(current)),
		currentActiveSources: make(map[string]bool, len(current)),
		segmentSuffix:        map[string]string{},
		segmentSuffixCounts:  map[string]int{},
		materialsBySeq:       map[int][]conversationTopicMaterial{},
		itemsBySeq:           map[int][]proto.Item{},
		sendToolIDs:          map[string]bool{},
		modelCurrent:         make([]conversationTopicModelTopic, 0, len(current)),
		modelNew:             make([]conversationTopicMaterial, 0, len(history.materials)),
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
	for _, item := range history.items {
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
	for i, material := range history.materials {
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
		idx.modelCurrent = append(idx.modelCurrent, conversationTopicModelTopic{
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
func (idx conversationTopicSourceIndex) Resolve(candidate conversationTopicModelTopic) (string, bool) {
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

// sanitizeConversationTopicProposals is the root adapter for the Conversation Topics component's bounded sanitizer.
func (s *Service) sanitizeConversationTopicProposals(ctx context.Context, resolved conversationTopicResolved,
	sourceIdx conversationTopicSourceIndex, history conversationTopicHistory, rawTopics []conversationTopicModelTopic, now time.Time) (
	[]db.AssistantConversationTopicRow, assistantwire.ConversationTopicFailure, error) {
	return topicprogress.Sanitize(ctx, resolved.key.LogicalConversationID, sourceIdx, history.items, sourceIdx.historyIDs, rawTopics, now,
		func(ctx context.Context, target, source string, items []proto.Item) string {
			return s.normalizeConversationTopicTarget(ctx, resolved, target, source, items)
		}, s.logf)
}

func conversationTopicModelFailure(err error) assistantwire.ConversationTopicFailure {
	if errors.Is(err, ai.ErrTruncated) {
		return assistantwire.ConversationTopicModelTruncated
	}
	return assistantwire.ConversationTopicModelError
}

func (s *Service) conversationTopicModel() conversationTopicJSONModel {
	if s.conversationTopicJSON != nil {
		return s.conversationTopicJSON
	}
	return s.models().PurposeModel("kb")
}

func conversationTopicJourneyReader(s *Service) topicprogress.JourneyReader {
	return func(ctx context.Context, todoID string) (topicprogress.JourneyInput, error) {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return topicprogress.JourneyInput{}, err
		}
		todo, ok := s.todoNow(todoID)
		if !ok {
			return topicprogress.JourneyInput{}, errors.New("linked to-do not found")
		}
		return s.todoJourneyInput(ctx, todo, true, false)
	}
}

func (s *Service) organizeConversationTopics(ctx context.Context, resolved conversationTopicResolved) error {
	_, err := s.organizeConversationTopicsWithOptions(ctx, resolved, false)
	return err
}

func (s *Service) organizeConversationTopicsWithOptions(ctx context.Context, resolved conversationTopicResolved, force bool) (bool, error) {
	snapshot, err := resolved.store.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		return false, err
	}
	if s.conversationTopicsBackoffActive(resolved.key, conversationTopicFailureSignature(resolved, snapshot), snapshot, force) {
		return false, nil
	}
	history, err := s.readConversationTopicHistoryResolved(ctx, &resolved, snapshot)
	if err != nil {
		if isConversationDeletedErr(err) {
			s.conversationTopicsClearBackoff(resolved.key)
			return false, nil
		}
		if isConversationTopicHistoryNotReady(ctx, err) {
			s.deferConversationTopicHistoryNotReady(resolved, snapshot, err)
			return false, nil
		}
		return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReadHistoryFailed, err)
	}
	if s.conversationTopicsBackoffActive(resolved.key, conversationTopicFailureSignature(resolved, snapshot), snapshot, force) {
		return false, nil
	}
	if len(history.items) == 0 && snapshot == nil {
		return false, nil
	}
	if len(history.items) == 0 && snapshot != nil && snapshot.Board.Freshness == "fresh" &&
		snapshot.Board.History == resolved.logical.History && snapshot.Board.Epoch == resolved.logical.Epoch &&
		snapshot.Board.ProjectionVersion == resolved.logical.ProjectionVersion {
		return false, nil
	}
	if len(history.materials) == 0 && snapshot == nil {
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
	if len(history.materials) > 0 {
		sourceIdx := newConversationTopicSourceIndex(current, history)
		input, err := json.Marshal(conversationTopicModelInput{Current: sourceIdx.modelCurrent, New: sourceIdx.modelNew})
		if err != nil {
			return false, err
		}
		var result conversationTopicModelResult
		system := prompts.RenderConversationTopicOrganization(prompts.ConversationTopicOrganization{Language: answerLanguage(s.hello(ctx).Locale), ProgressLimit: assistantwire.ConversationTopicOrganizerProseTopicsMax})
		req := ai.Request{
			System:          system,
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: string(input)}},
			MaxTokens:       conversationTopicMaxTokens,
			DisableThinking: true,
			BoundOutput:     true,
		}
		if err := s.conversationTopicModel().JSONRequest(ctx, req, &result); err != nil {
			// A gate pause (held connection or a slot wait that outlasted this attempt's deadline) is a deferral:
			// retry on the transient path and never write an error board, including on a cold start.
			var paused *ai.PausedError
			if errors.As(err, &paused) {
				s.deferConversationTopicPaused(resolved, snapshot, paused)
				return false, nil
			}
			return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, conversationTopicModelFailure(err), err)
		}
		if strings.TrimSpace(result.Goal) != "" {
			goal = strings.TrimSpace(result.Goal)
		}
		if snapshot == nil && len(result.Topics) == 0 {
			return false, nil
		}
		removedIDs = result.RemovedTopicIDs
		now := time.Now().UTC()
		var failCode assistantwire.ConversationTopicFailure
		proposed, failCode, err = s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, result.Topics, now)
		if err != nil {
			return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, failCode, err)
		}
	}
	evidence := map[string]string{}
	for _, candidate := range proposed {
		evidence[candidate.ID] = s.conversationTopicProofFromItems(ctx, resolved, snapshot, candidate, history.items)
	}
	reconciled, err := reconcileConversationTopicsWithRemovals(current, proposed, removedIDs, evidence)
	if err != nil {
		return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicReconcileFailed, err)
	}
	reconciled.topics = topicprogress.AttachProgress(current, proposed, reconciled.topics)
	freshness, err := conversationtopicsadapt.OrganizationFreshness("complete")
	if history.throughID == "" || history.throughSeq <= 0 {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	} else if history.incomplete {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	}
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, Goal: goal, CoveredThroughItemID: history.throughID,
		CoveredThroughSeq: history.throughSeq, History: resolved.logical.History, Epoch: resolved.logical.Epoch,
		ProjectionVersion: resolved.logical.ProjectionVersion, Freshness: freshness.Freshness, UpdatedAt: now}
	if err := conversationtopicsadapt.AutomaticBoard(conversationtopicsadapt.Record{MachineID: board.MachineID, Space: board.Space,
		LogicalConversationID: board.LogicalConversationID, Goal: board.Goal, CoveredThroughItemID: board.CoveredThroughItemID,
		CoveredThroughSeq: board.CoveredThroughSeq, History: board.History, Epoch: board.Epoch, ProjectionVersion: board.ProjectionVersion,
		Freshness: board.Freshness, UpdatedAt: board.UpdatedAt}); err != nil {
		return false, s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicBoardInvalid, err)
	}
	topicprogress.Enrich(ctx, history.items, reconciled.topics, board, conversationTopicJourneyReader(s))
	updated, err := topicprogress.Apply(ctx, resolved.store, resolved.key, expected, board, reconciled.topics, reconciled.pruned...)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		s.conversationTopicsDirty(resolved.key)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.conversationTopicsClearBackoff(resolved.key)
	s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	return freshness.Freshness == "incomplete" && history.hasMoreTail && history.throughSeq > history.previousSeq, nil
}

func (s *Service) commitConversationTopicFailure(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot, code assistantwire.ConversationTopicFailure, cause error) error {
	if code == "" {
		code = assistantwire.ConversationTopicOrganizationFailed
	}
	var minDelay time.Duration
	var pinnedLimit bool
	if errors.Is(cause, db.ErrAssistantConversationTopicLimit) {
		minDelay = conversationTopicErrorBackoffMax
		pinnedLimit = snapshot != nil && conversationTopicsAllUserOverridesAtLimit(snapshot.Topics)
	}
	delay := s.conversationTopicsRecordError(resolved.key, conversationTopicFailureSignature(resolved, snapshot), minDelay, pinnedLimit)
	s.logf("conversation topics: %s failed for %s (backoff %s): %v", code, short(resolved.key.LogicalConversationID), delay, cause)
	expected := int64(0)
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, History: resolved.logical.History,
		Epoch: resolved.logical.Epoch, ProjectionVersion: resolved.logical.ProjectionVersion,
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
	if runCtx := s.runCtx(); runCtx != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
	}
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), conversationTopicFailureWriteTimeout)
	defer cancelWrite()
	if runCtx := s.runCtx(); runCtx != nil {
		stopShutdownCancel := context.AfterFunc(runCtx, cancelWrite)
		defer stopShutdownCancel()
	}
	updated, err := resolved.store.ApplyAssistantConversationTopicsAutomatic(writeCtx, resolved.key, expected, board, nil)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		s.conversationTopicsClearBackoff(resolved.key)
		s.conversationTopicsDirty(resolved.key)
		return nil
	}
	if err == nil {
		s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	}
	return err
}
