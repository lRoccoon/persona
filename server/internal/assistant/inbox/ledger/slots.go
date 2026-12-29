package ledger

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Only so many items are processed at once. What wakes a conversation on its own waits for a place, the oldest first;
// the user's own words do not.

// RunningLocked is how many conversations take a place. The caller holds mu.
func (b *Book) RunningLocked() int {
	n := 0
	for _, it := range b.items {
		if b.closing.Held(it) || it.ConversationRunning() {
			n++
		}
	}
	return n
}

func (b *Book) dueChecksLocked(now time.Time) []*record.InboxItem {
	return inboxreconcile.OrderedDue(b.items, func(it *record.InboxItem) bool { return it.CheckDue(now) },
		func(it *record.InboxItem) (time.Time, string) { return *it.Follow.CheckAt, it.ID })
}

func (b *Book) wakesLocked(due []*record.InboxItem) []inboxreconcile.Wake[*record.InboxItem] {
	return inboxreconcile.OrderWakes(b.items, due, (*record.InboxItem).HeldWakeSince, (*record.InboxItem).NextCheck,
		func(it *record.InboxItem) string { return it.ID })
}

// AdmitFreshWakesLocked lets the held wakes of the items in fresh go at once, but only while none overtakes an older
// one or a due look. The caller holds mu.
func (b *Book) AdmitFreshWakesLocked(cfg assistantwire.InboxAgentConfig, now time.Time, fresh map[*record.InboxItem]bool) {
	if !cfg.Enabled || len(fresh) == 0 {
		return
	}
	running := b.RunningLocked()
	for _, c := range b.wakesLocked(b.dueChecksLocked(now)) {
		it, source, check := c.Parts()
		if check || !source || !fresh[it] || running >= cfg.EffectiveConcurrency() {
			return
		}
		it.AdmitWakes(now)
		if it.ConversationRunning() {
			running++
		}
	}
}

// CheckFollowUps starts the looks that are due, and the held wakes, as places allow. A matter nobody can look at, or
// that was looked at in vain often enough, goes back to the user.
func (b *Book) CheckFollowUps(ctx context.Context, cfg assistantwire.InboxAgentConfig, now time.Time) {
	now = now.UTC()
	var changed []*Write
	taken := map[*record.InboxItem]bool{}
	b.mu.Lock()
	due, running := b.dueChecksLocked(now), b.RunningLocked()
	if cfg.Enabled {
		for _, c := range b.wakesLocked(due) {
			it, source, check := c.Parts()
			if running >= cfg.EffectiveConcurrency() {
				break
			}
			w := BeginWrite(it)
			if source {
				it.AdmitWakes(now)
			}
			if check {
				it.Follow.Checks++
				it.Follow.Due, it.Follow.CheckAt = false, nil
				b.chainCheckLocked(it, "check_started", now)
				it.Agent.ClearTurnRetry(false)
				it.Tell(it.CheckNote(), true, now)
				it.SetHandling(record.HandlingLooking, "", now)
			}
			taken[it] = true // an admitted wake owns this pass's place, including after the third empty check
			b.Settle(w)
			changed = append(changed, w)
			if it.ConversationRunning() {
				running++
			}
		}
	}
	for _, it := range due {
		alone := !cfg.Enabled || it.Agent == nil || it.Agent.SessionID == ""
		if taken[it] || !alone && it.Follow.Checks < record.FollowUpAskChecks {
			continue // under way, or still due behind capacity and the older queue entries
		}
		w := BeginWrite(it)
		it.Follow.Due, it.Follow.CheckAt = alone, nil
		it.Tier = record.TierAction
		it.SetHandling(record.HandlingDone, "", now)
		if alone {
			b.chainCheckLocked(it, "check_due", now)
		} else {
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainCheck, At: now, Via: record.ViaAssistant,
				Text: i18n.T(b.UserLang(), "assistant-inbox_chain.check_follow_up_ask")})
		}
		b.Settle(w)
		changed = append(changed, w)
	}
	b.mu.Unlock()
	b.SaveWrites(ctx, changed, "its due follow-up checks")
}

// chainCheckLocked records a due look, with the next step when there is one.
func (b *Book) chainCheckLocked(it *record.InboxItem, key string, now time.Time) {
	var args i18n.Args
	if next := it.Follow.Next; next != "" {
		key += "_next"
		args = i18n.Args{"next": next}
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainCheck, At: now, Via: record.ViaAssistant, Detail: it.Follow.Next,
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain."+key, args)})
}

// ReleaseAgents returns unfinished work of the conversations to the user: the handling was switched off.
func (b *Book) ReleaseAgents(ctx context.Context, now time.Time) {
	b.SaveWrites(ctx, b.changeEach(func(it *record.InboxItem) *Write {
		return b.releaseAgentLocked(it, record.HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), now, true)
	}), "the disabled AI twin's work")
}

// changeEach collects the writes change makes to the items; nil for one it leaves alone.
func (b *Book) changeEach(change func(*record.InboxItem) *Write) []*Write {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*Write
	for _, it := range b.items {
		if w := change(it); w != nil {
			out = append(out, w)
		}
	}
	return out
}

// The times something happens to an item on its own, for the one timer of each kind.

func (b *Book) AutoStarts() []time.Time   { return b.deadlines((*record.InboxItem).AutoStart) }
func (b *Book) QuietEnds() []time.Time    { return b.deadlines((*record.InboxItem).QuietEnd) }
func (b *Book) DeliveryEnds() []time.Time { return b.deadlines((*record.InboxItem).DeliveryEnd) }

func (b *Book) deadlines(at func(*record.InboxItem) (time.Time, bool)) []time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return inboxautoagent.CollectMapDeadlines(b.items, at)
}

// ReconcileAutoStarts drops or pauses the suggested Agents' own starts that the settings and policies do not allow now.
func (b *Book) ReconcileAutoStarts(ctx context.Context, cfg assistantwire.InboxAgentConfig, now time.Time, loc *time.Location) {
	b.SaveWrites(ctx, b.changeEach(func(it *record.InboxItem) *Write {
		if !it.StartsAlone() {
			return nil
		}
		g := it.Suggestion
		allowed, pause := inboxautoagent.AllowsAutoStartForTierAt(cfg, b.policyAutoAgentLocked(it), it.ResponseTier, now, loc)
		drop, paused, changed := inboxautoagent.ReconcileSuggestionAutoStart(allowed, b.PolicyTwinLocked(it) == TwinNever, pause, g.AutoStartAt != nil, g.AutoStartPaused)
		if !changed {
			return nil
		}
		w := BeginWrite(it)
		if drop {
			g.AutoStartAt = nil
		}
		g.AutoStartPaused = paused
		b.Settle(w)
		return w
	}), "reconciled auto-start deadlines")
}

// EndQuiet lets the chats go that need not be waited for any more. quiet says whether an item's chat still may be; it
// only reads the item. among limits it to some items, by id and newest message; nil for all.
func (b *Book) EndQuiet(ctx context.Context, now time.Time, quiet func(*record.InboxItem) bool, among func(id, last string) bool) {
	b.SaveWrites(ctx, b.changeEach(func(it *record.InboxItem) *Write {
		if it.Agent == nil || it.Agent.DebounceUntil.IsZero() || among != nil && !among(it.ID, it.Last) ||
			!inboxautoagent.ChatDebounceExpired(it.Agent.DebounceUntil, now, quiet(it)) {
			return nil
		}
		w := BeginWrite(it)
		it.Timing().Released(it.Last)
		it.Agent.DebounceUntil = time.Time{}
		b.Settle(w)
		return w
	}), "cleared chat debounce deadlines")
}

// OwedNotes are the items whose conversations are due a delivery; quiet is EndQuiet's.
func (b *Book) OwedNotes(now time.Time, quiet func(*record.InboxItem) bool) []*record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*record.InboxItem
	for _, it := range b.items {
		if it.Agent != nil && it.OwesNotes(now, quiet(it)) {
			out = append(out, it)
		}
	}
	return out
}

// prepareRetryLocked starts the handling the user asked to try again: a linked Agent is looked at first, and its stop
// releases the held note. The caller holds mu, and settles and saves the write.
func (b *Book) prepareRetryLocked(it *record.InboxItem, now time.Time) *Write {
	w := BeginWrite(it)
	reason := it.PrepareRetry(now)
	it.ResetFollowChecks()
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainInstructed, At: now, Via: record.ViaUser,
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.retry_requested"), Detail: reason})
	it.Tell(record.RetryNote(i18n.T(b.UserLang(), "assistant-inbox_agent.retry_instruction", i18n.Args{"reason": reason})), false, now)
	if it.LatestAgentLink() != nil {
		it.Agent.State = record.AgentRunning
		it.SetHandling(record.HandlingAgent, "", now)
	} else {
		it.WakeForRetry(now)
	}
	return w
}

// Why a retry is refused.
var (
	ErrRetryStale = i18n.ErrEnglish("inbox-errors.retry_stale")
	ErrRetryOff   = i18n.ErrEnglish("assistant-inbox_agent.disabled")
	ErrRetryNever = i18n.ErrEnglish("assistant-inbox_agent.never")
)

// Retry tries a failed handling again. A refusal comes with the item as listed.
func (b *Book) Retry(ctx context.Context, id string, on bool, policy record.ReplyPolicySpec, now time.Time) (record.InboxItem, error) {
	b.mu.Lock()
	it := b.items[id]
	var err error
	switch {
	case it == nil:
		b.mu.Unlock()
		return record.InboxItem{}, ErrNoItem
	case !it.RetryableFailure():
		err = ErrRetryStale
	case !on:
		err = ErrRetryOff
	case b.PolicyTwinLocked(it) == TwinNever:
		err = ErrRetryNever
	case policy.Enabled() && !record.ReplyPolicyAllowsQueue(it, policy):
		err = record.ErrReplyPolicyBlocked
	}
	if err != nil {
		defer b.mu.Unlock()
		return it.Listed(), err
	}
	w := b.prepareRetryLocked(it, now)
	b.Settle(w)
	a := it.Agent
	b.mu.Unlock()
	failed := b.SaveWrites(ctx, []*Write{w}, "its handling retry")[id]
	b.mu.Lock()
	defer b.mu.Unlock()
	a.RetrySettled()
	if failed {
		return record.InboxItem{}, ErrNotPersisted
	}
	return it.Listed(), nil
}

// SpawnedTodos is what the to-dos an item's conversations added are judged by once the item is answered or filed.
type SpawnedTodos struct {
	session                                string
	todos                                  []string
	agents                                 map[string]bool
	openItems, sharedTodos, sharedSessions map[string]bool
}

// SpawnedTodos reads it; false for an item no conversation worked on.
func (b *Book) SpawnedTodos(id string) (SpawnedTodos, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil || it.Agent == nil {
		return SpawnedTodos{}, false
	}
	s := SpawnedTodos{session: it.Agent.SessionID, todos: slices.Clone(it.Agent.SpawnedTodoIDs), agents: inboxcontext.NonEmptyStringSet(it.Chain, record.InboxChainEntry.AgentSession)}
	s.openItems, s.sharedTodos, s.sharedSessions = inboxcontext.CollectSettleScope(b.items, id, func(o *record.InboxItem) (string, bool, []string, []string) {
		return o.ID, o.Open(), o.LinkedTodos(), inboxcontext.MapStrings(o.Chain, record.InboxChainEntry.AgentSession)
	})
	return s, true
}

// Session is the item's processing conversation, Todos the to-dos it is known to have added, and Agents the
// conversations started for the item.
func (s SpawnedTodos) Session() string         { return s.session }
func (s SpawnedTodos) Todos() []string         { return s.todos }
func (s SpawnedTodos) Agents() map[string]bool { return s.agents }

// Others are the other open items, and the to-dos and conversations they have.
func (s SpawnedTodos) Others() (items, todos, sessions map[string]bool) {
	return s.openItems, s.sharedTodos, s.sharedSessions
}

// ConversationStartedAgent records that the conversation self started an Agent for its item; todo is the to-do it added
// for it, "" for none. It returns the item to save, or, for one that was filed while its Agent started on its own, the
// id of the item whose Agent is to be stopped.
func (b *Book) ConversationStartedAgent(self, machine, session, title, todo string, on bool, now time.Time) (it *record.InboxItem, stop string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it = record.OfAgentSession(b.items, self)
	if it == nil || !it.Open() {
		if it != nil && b.acting[it.ID] {
			return nil, it.ID
		}
		return nil, ""
	}
	if todo != "" {
		it.Agent.SpawnedTodoIDs = inboxcontext.AppendSpawnedTodoID(it.Agent.SpawnedTodoIDs, todo)
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgent, At: now.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain.agent", i18n.Args{"title": title}),
		Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: machine, SessionID: session}})
	if on && it.Suggestion == nil {
		t := now.UTC()
		it.Agent.StartedAt = &t
		it.SetHandling(record.HandlingAgent, "", now)
	}
	return it, ""
}
