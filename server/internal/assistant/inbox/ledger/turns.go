package ledger

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Escalate queues the new messages of the items a conversation is to process, for those among names (nil for all).
// cooldown says how long an item's chat still may be waited for; it only reads the item. allowed are the writes whose
// items the policy already lets go on.
func (b *Book) Escalate(since, now time.Time, policy record.ReplyPolicySpec, raw *assistantwire.InboxReplyPolicyConfig, cfg assistantwire.InboxAgentConfig,
	cooldown func(*record.InboxItem) time.Duration, among func(id, last string) bool) (changed, allowed []*Write) {
	changed = b.changeEach(func(it *record.InboxItem) *Write {
		twin := b.PolicyTwinLocked(it)
		if among != nil && !among(it.ID, it.Last) || !it.Escalates(policy, raw, twin, twin == TwinNever, twin == TwinFirst, among != nil, since) {
			return nil
		}
		w := BeginWrite(it)
		it.TakeNewMessages(cfg, cooldown(it), among != nil, now)
		b.Settle(w)
		if !record.ReplyPolicyQueuePending(it, raw) && !record.ReplyPolicyQueueBlocked(it, raw) {
			allowed = append(allowed, w)
		}
		return w
	})
	return changed, allowed
}

// detachLostLocked takes a conversation off its item that is gone or cannot be told anything, and with requeue has
// another one take over, at once when it says so. The caller holds mu.
func (b *Book) detachLostLocked(it *record.InboxItem, session string, requeue, crossEngine bool, now time.Time) (startNow bool) {
	a := it.Agent
	if a == nil {
		return false
	}
	a.Lost = inboxreconcile.AppendLostSession(a.Lost, session)
	a.MachineID, a.SessionID, a.WakeSlot = "", "", false
	a.TurnRetries = 0
	a.ClearDeliveryBackoff()
	if it.Handling != nil {
		it.Handling.MachineID, it.Handling.SessionID = "", ""
	}
	b.Relist(it.ID)
	if !requeue {
		a.Pending = nil
		return false
	}
	if crossEngine {
		a.State, a.Attempts, a.RetryAfter, a.Wake, a.DebounceUntil = record.AgentQueued, 0, nil, true, time.Time{}
		return true
	}
	next, retryAt, allowed := inboxreconcile.SessionRecoveryDecision(a.RecoveryAttempts, now)
	if !allowed {
		a.State, a.Attempts, a.RetryAfter = record.AgentFailed, 0, nil
		b.FailHandlingLocked(it, i18n.T(b.UserLang(), "assistant-inbox_agent.start_gave_up"), now)
		return false
	}
	a.RecoveryAttempts = next
	a.State, a.Attempts, a.RetryAfter, a.Wake = record.AgentQueued, 0, retryAt, true
	return retryAt == nil
}

// OpenTurns are the items whose turn is to be looked at, and the writes that queued again those whose start was lost: a
// conversation still not known after expiry.
func (b *Book) OpenTurns(now, expiry time.Time) (turns []*record.InboxItem, requeued []*Write) {
	requeued = b.changeEach(func(it *record.InboxItem) *Write {
		inspect, requeue := it.TurnOpen(now, expiry)
		if inspect {
			turns = append(turns, it)
		}
		if !requeue {
			return nil
		}
		w := BeginWrite(it)
		it.Agent.State, it.Agent.StartedAt = record.AgentQueued, nil
		b.Settle(w)
		return w
	})
	return turns, requeued
}

// Turn is what a conversation's turn on an item was when it was looked at. What is found out about it settles that turn
// only.
type Turn struct {
	b                      *Book
	it                     *record.InboxItem
	machine, session, name string
	back, state            string
	started                *time.Time
	wake, ready, retrying  bool
	link                   *record.InboxChainLink
}

// Turn looks at it; false when there is none any more.
func (b *Book) Turn(it *record.InboxItem) (Turn, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := it.Agent
	if a == nil || a.SavingRetry() || !it.Open() {
		return Turn{}, false
	}
	t := Turn{b: b, it: it, machine: a.MachineID, session: a.SessionID, name: a.ProcessingTurn, back: a.Back, state: record.HandlingLooking, started: a.StartedAt,
		wake: a.Wake, ready: a.HasReadyPending(), retrying: a.HasRetryNote()}
	if it.Handling != nil {
		t.state = it.Handling.State
	}
	if t.state == record.HandlingAgent {
		t.link = it.LatestAgentLink()
	}
	return t, true
}

func (t Turn) Conversation() (machine, session string) { return t.machine, t.session }

// State is the item's: the conversation looks at it, or waits for an Agent.
func (t Turn) State() string { return t.state }

// Agent is the Agent it waits for; nil when none is known.
func (t Turn) Agent() *record.InboxChainLink { return t.link }

// Longer reports whether the turn takes longer than d.
func (t Turn) Longer(d time.Duration, now time.Time) bool {
	return t.started != nil && now.Sub(*t.started) > d
}

// FromWaiting reports whether the item waited for the other side before the turn.
func (t Turn) FromWaiting() bool { return t.back == record.HandlingWaiting }

// Told reports whether the conversation was to do something, and whether it is owed notes.
func (t Turn) Told() (wake, ready bool) { return t.wake, t.ready }

// AskedAgain reports whether the user asked to try the handling again.
func (t Turn) AskedAgain() bool { return t.retrying }

// StillWithAgent reports whether the item still waits for its Agent in the same conversation: a stop may have been told
// or held since.
func (t Turn) StillWithAgent() bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	it := t.it
	return it.Agent != nil && it.Agent.SessionID == t.session && it.Handling != nil && it.Handling.State == record.HandlingAgent && !it.DeferredAgentStop()
}

// Retry goes on with the retry whose Agent is gone; nil when the turn is another one now.
func (t Turn) Retry(cfg assistantwire.InboxAgentConfig, now time.Time) *Write {
	b, it := t.b, t.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if !it.Open() || it.Agent == nil || it.Agent.ProcessingTurn != t.name || !inboxview.SameJSONTime(it.Agent.StartedAt, t.started) ||
		it.Handling == nil || it.Handling.State != record.HandlingAgent || !it.Agent.HasRetryNote() {
		return nil
	}
	w := BeginWrite(it)
	it.WakeForRetry(now)
	if it.Agent.DeferredAt != nil {
		b.AdmitFreshWakesLocked(cfg, now, map[*record.InboxItem]bool{it: true})
	}
	b.Settle(w)
	return w
}

// TurnEnd is how a turn ended.
type TurnEnd struct {
	reason           string
	gone, again      bool
	waiting, settled bool
}

// TurnGone: the conversation is not there any more.
func TurnGone() TurnEnd { return TurnEnd{gone: true} }

// TurnFailed: it failed for reason. waiting has the item wait for the other side again, again takes the turn once more
// while that is allowed, and settled says it holds only while nothing new was told to the conversation.
func TurnFailed(reason string, waiting, again, settled bool) TurnEnd {
	return TurnEnd{reason: reason, waiting: waiting, again: again, settled: settled}
}

// End settles the turn. It returns nil when the turn moved on since: a wake queued meanwhile can keep the same
// conversation and state. notify is what the user is told once the write is stored.
func (t Turn) End(e TurnEnd, now time.Time) (w *Write, notify *assistantwire.Notification) {
	b, it := t.b, t.it
	b.mu.Lock()
	defer b.mu.Unlock()
	a := it.Agent
	if b.items[it.ID] != it || !it.Open() || a == nil || a.SavingRetry() ||
		a.MachineID != t.machine || a.SessionID != t.session || a.ProcessingTurn != t.name ||
		it.Handling != nil && it.Handling.State != t.state || a.Back != t.back || !inboxview.SameJSONTime(a.StartedAt, t.started) ||
		it.DeferredAgentStop() || e.settled && (a.Wake || a.HasReadyPending()) {
		return nil, nil
	}
	w = BeginWrite(it)
	defer b.Settle(w)
	if e.gone {
		b.detachLostLocked(it, t.session, true, false, now)
		return w, nil
	}
	next, retryAt, may := inboxreconcile.TurnRetryDecision(a.TurnRetries, now)
	switch {
	case e.again && may:
		a.TurnRetries = next
		a.ClearDeliveryBackoff()
		it.Tell(record.ContinueNote(), true, now)
		if retryAt != nil {
			a.HoldDelivery(*retryAt)
		}
	case it.Suggestion != nil: // new messages left its suggestion standing: it still holds
		a.TurnRetries = 0
		it.SetHandling(record.HandlingDone, "", now)
	case e.waiting && t.FromWaiting():
		it.ResumeWaiting(now)
	default:
		if n := a.AutoAgentNotify; n != nil {
			failed := inboxautoagent.BuildFailedNotification(b.UserLang(), it.ID, it.Title, e.reason, cmp.Or(a.MachineID, n.MachineID), cmp.Or(a.SessionID, n.SessionID), n.TriggerVersion)
			notify, a.AutoAgentNotify = &failed, nil
		}
		b.FailHandlingLocked(it, e.reason, now)
	}
	return w, notify
}

// AgentStop is the end of an Agent's turn: detail is its last words, or why it failed.
type AgentStop struct {
	sess   proto.Session
	failed bool
	detail string
}

func NewAgentStop(sess proto.Session, failed bool, detail string) AgentStop {
	return AgentStop{sess: sess, failed: failed, detail: detail}
}

// ToldStop is who hears of an Agent's stop.
type ToldStop struct {
	tell   []*record.InboxItem
	notify []assistantwire.Notification
	saved  bool
}

// Tell are the items whose conversations are owed the news, and Notify what the user is told.
func (t ToldStop) Tell() []*record.InboxItem            { return t.tell }
func (t ToldStop) Notify() []assistantwire.Notification { return t.notify }

// Saved reports whether every item keeps it; one that does not hears of it again.
func (t ToldStop) Saved() bool { return t.saved }

// AgentStopped tells it to the items the Agent was started for. Their conversations take a turn as places allow.
func (b *Book) AgentStopped(ctx context.Context, s AgentStop, cfg assistantwire.InboxAgentConfig, now time.Time) ToldStop {
	tell, notify := map[*Write]bool{}, map[*Write]assistantwire.Notification{}
	fresh := map[*record.InboxItem]bool{}
	var writes []*Write
	b.mu.Lock()
	for _, it := range b.items {
		w := b.agentStoppedLocked(it, s, cfg.Enabled, now, fresh, tell, notify)
		if w != nil {
			writes = append(writes, w)
		}
	}
	b.AdmitFreshWakesLocked(cfg, now, fresh)
	for _, w := range writes {
		b.Settle(w)
	}
	b.mu.Unlock()
	b.SaveWrites(ctx, writes, "an Agent's stop")
	out := ToldStop{saved: true}
	for _, w := range writes {
		if w.Undone() {
			out.saved = false
			continue
		}
		if tell[w] {
			out.tell = append(out.tell, w.Item())
		}
		if n, ok := notify[w]; ok {
			out.notify = append(out.notify, n)
		}
	}
	return out
}

func (b *Book) agentStoppedLocked(it *record.InboxItem, s AgentStop, on bool, now time.Time, fresh map[*record.InboxItem]bool, tell map[*Write]bool, notify map[*Write]assistantwire.Notification) *Write {
	linked, known := it.AgentStopKnown(s.sess)
	a := it.Agent
	if !it.Open() || !linked || a != nil && a.SavingRetry() {
		return nil
	}
	latest := it.LatestAgentLink()
	current := latest != nil && latest.MachineID == s.sess.MachineID && latest.SessionID == s.sess.SessionID
	retry := on && current && a != nil && a.HasRetryNote() && it.Handling != nil && it.Handling.State == record.HandlingAgent
	if known && !retry {
		return nil
	}
	w := BeginWrite(it)
	reuse := it.ConversationRunning()
	if !known {
		turnAt := s.sess.UpdatedAt.UTC()
		key := "assistant-inbox_chain.agent_stopped"
		if s.failed {
			key += "_failed"
		}
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgentStopped, At: it.AgentStopAt(s.sess, now), TurnAt: &turnAt,
			Text: i18n.T(b.UserLang(), key), Detail: s.detail, Via: record.ViaAgent,
			Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: s.sess.MachineID, SessionID: s.sess.SessionID}})
	}
	note := record.AgentStoppedNote(s.sess, s.detail, s.failed)
	switch {
	case retry:
		it.Tell(note, false, now)
		it.WakeForRetry(now)
		fresh[it], tell[w] = a.DeferredAt != nil, true
	case on && a != nil && a.SessionID != "" && !(current && it.Handling != nil && it.Handling.State == record.HandlingFailed):
		tell[w] = true
		if !current {
			// An older Agent's result is informational only and neither flushes a held wake nor reserves capacity.
			it.Tell(note, false, now)
			break
		}
		// A stopped current Agent is never a state to restore; an earlier waiting restoration point stays intact.
		// HandlingAgent or waiting remains visible until admission, so a held stop consumes no looking slot.
		if a.Back == record.HandlingAgent {
			a.Back = ""
		}
		it.QueueWake(note, reuse, now)
		fresh[it] = a.DeferredAt != nil
	}
	if a == nil || a.AutoAgentNotify == nil || !inboxautoagent.MatchesStoppedAgent(a.AutoAgentNotify.MachineID, a.AutoAgentNotify.SessionID, s.sess.MachineID, s.sess.SessionID, current) {
		return w
	}
	machine, session, trigger := cmp.Or(a.MachineID, s.sess.MachineID), cmp.Or(a.SessionID, s.sess.SessionID), a.AutoAgentNotify.TriggerVersion
	switch {
	case s.failed:
		notify[w] = inboxautoagent.BuildFailedNotification(b.UserLang(), it.ID, it.Title, s.detail, machine, session, trigger)
		a.AutoAgentNotify = nil
	case tell[w]:
		a.AutoAgentNotify.AgentStopped, a.AutoAgentNotify.AgentFailed = true, false
	default:
		notify[w] = inboxautoagent.BuildReadyNotification(b.UserLang(), it.ID, it.Title, s.detail, "", machine, session, trigger)
		a.AutoAgentNotify = nil
	}
	return w
}

// AgentReady is the notice that an Agent that started on its own came to a suggestion.
type AgentReady struct {
	b       *Book
	it      *record.InboxItem
	trigger int
	notice  assistantwire.Notification
}

// AgentReady builds it for the suggestion at version; false when the user was told or answered since.
func (b *Book) AgentReady(id string, version, trigger int) (AgentReady, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil || !it.Open() || it.Suggestion == nil || it.Suggestion.Version != version || it.Agent == nil {
		return AgentReady{}, false
	}
	a, n := it.Agent, it.Agent.AutoAgentNotify
	if n == nil || !n.AgentStopped || n.TriggerVersion != trigger {
		return AgentReady{}, false
	}
	return AgentReady{b: b, it: it, trigger: trigger, notice: inboxautoagent.BuildReadyNotification(b.UserLang(), it.ID, it.Title, it.Suggestion.Text, it.Suggestion.Note,
		cmp.Or(a.MachineID, n.MachineID), cmp.Or(a.SessionID, n.SessionID), version)}, true
}

func (r AgentReady) Notice() assistantwire.Notification { return r.notice }

// Told remembers that the user was told.
func (r AgentReady) Told(ctx context.Context) {
	b, it := r.b, r.it
	b.mu.Lock()
	told := b.items[it.ID] == it && it.Agent != nil && it.Agent.AutoAgentNotify != nil && it.Agent.AutoAgentNotify.TriggerVersion == r.trigger
	if told {
		it.Agent.AutoAgentNotify = nil
	}
	b.mu.Unlock()
	if told {
		b.Save(ctx, []*record.InboxItem{it})
	}
}

// AgentNeeded reports whether the item is open, and whether another open one has that Agent or conversation too: it is
// not stopped then.
func (b *Book) AgentNeeded(id, machine, session string) (open, shared bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	shared = inboxautoagent.SessionSharedByOtherOpen(b.items, id, func(o *record.InboxItem) bool {
		a := o.Agent
		return o.ID != id && o.Open() && (o.LinksAgent(machine, session) || a != nil && (a.SessionID == session || a.AutoAgentNotify != nil && a.AutoAgentNotify.SessionID == session))
	})
	return it != nil && it.Open(), shared
}

// ConversationNeeded reports whether an open item is processed by that conversation.
func (b *Book) ConversationNeeded(machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return inboxautoagent.SessionSharedByOtherOpen(b.items, "", func(o *record.InboxItem) bool {
		return o.Open() && o.Agent != nil && o.Agent.SessionID == session && (machine == "" || o.Agent.MachineID == "" || b.sameMachine(o.Agent.MachineID, machine))
	})
}

// AgentBraked says on a filed item's history that its Agent was stopped with it; text says why.
func (b *Book) AgentBraked(ctx context.Context, id, machine, session, text string, now time.Time) {
	b.mu.Lock()
	it := b.items[id]
	filed := it != nil && !it.Open()
	if filed {
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgentStopped, At: now.UTC(), Via: record.ViaAssistant, Text: text,
			Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: machine, SessionID: session}})
	}
	b.mu.Unlock()
	if filed {
		b.Save(ctx, []*record.InboxItem{it})
	}
}
