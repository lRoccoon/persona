package ledger

import (
	"context"
	"crypto/rand"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Reservation is a place taken for an item whose conversation is being started. The start waits for machines and
// settings, so what the item was is kept: a start that does not happen gives back only the reservation. Notes, content,
// handling and other state that arrived meanwhile are concurrent work.
type Reservation struct {
	b                    *Book
	it                   *record.InboxItem
	agent                *record.InboxAgent
	turn                 string
	prevTurn, prevState  string
	prevStart, prevRetry *time.Time
	prevAttempts         int
	version              string // the content the first message is made from
	carried, seq         int    // the notes and the suggestion it was made with
}

// SortQueuedLocked orders the items waiting for a conversation: what a policy puts first, then the newest. The caller
// holds mu.
func (b *Book) SortQueuedLocked(queued []*record.InboxItem) {
	sort.SliceStable(queued, func(i, j int) bool {
		if fi, fj := b.PolicyTwinLocked(queued[i]) == TwinFirst, b.PolicyTwinLocked(queued[j]) == TwinFirst; fi != fj {
			return fi
		}
		return queued[i].UpdatedAt.After(queued[j].UpdatedAt)
	})
}

// ReserveStarts takes places for the items that wait for a conversation, while fewer than places are looked at. existing
// knows the conversation a start found before (the process may have restarted during it): the item goes on in that one
// instead, and is returned in adopted. An item a policy takes off the queue goes back to the user. among limits it to
// some items, by id and newest message; nil for all.
func (b *Book) ReserveStarts(ctx context.Context, places int, rules ReplyRules, existing func(id string) (assistantwire.SessionRef, bool), among func(id, last string) bool, now time.Time) (starts []*Reservation, adopted []*record.InboxItem) {
	var queued []*record.InboxItem
	var released, found []*Write
	release := func(it *record.InboxItem, key string) {
		if w := b.releaseAgentLocked(it, record.HandlingDone, i18n.T(b.UserLang(), key), now, false); w != nil {
			released = append(released, w)
		}
	}
	b.mu.Lock()
	running := b.RunningLocked()
	for _, it := range b.items {
		if it.Agent == nil {
			continue
		}
		if b.VisibilityWithMembersExcludedLocked(it, rules.visibility) {
			release(it, "assistant-inbox_agent.never")
			continue
		}
		if among != nil && !among(it.ID, it.Last) {
			continue
		}
		if key, due := it.StartQueued(rules.policy, b.PolicyTwinLocked(it) == TwinNever, now); key != "" {
			release(it, key)
		} else if due {
			queued = append(queued, it)
		}
	}
	b.SortQueuedLocked(queued)
	for _, it := range queued {
		if to, ok := existing(it.ID); ok && !it.Agent.FoundGone(to.SessionID) {
			w := BeginWrite(it)
			it.Agent.MachineID, it.Agent.SessionID, it.Agent.Wake, it.Agent.StartedAt = to.MachineID, to.SessionID, true, &now
			it.Agent.ClearDeliveryBackoff()
			it.SetHandling(record.HandlingLooking, "", now)
			b.Settle(w)
			found, adopted = append(found, w), append(adopted, it)
		} else if len(starts) < places-running {
			starts = append(starts, b.reserveLocked(it, now))
		}
	}
	b.mu.Unlock()
	// A failed release stays queued for the next pass, but never starts under the rule.
	b.SaveWrites(ctx, released, "the AI twin policy's queued work")
	// An adoption whose row failed is undone (no conversation again): its notes wait, and the next pass adopts it.
	b.SaveWrites(ctx, found, "the adoption of its conversation")
	return starts, adopted
}

func (b *Book) reserveLocked(it *record.InboxItem, now time.Time) *Reservation {
	a := it.Agent
	if a.DeferredAt != nil {
		// A missing conversation recovered with held work reaches its first message only after this capacity check.
		// Admit now so that message includes every note and the replay establishes the same restoration state.
		it.AdmitWakes(now)
	}
	r := &Reservation{b: b, it: it, agent: a, turn: rand.Text(), prevTurn: a.ProcessingTurn, prevState: a.State, prevStart: a.StartedAt, prevRetry: a.RetryAfter, prevAttempts: a.Attempts}
	it.Timing().Released(it.Last)
	a.State, a.StartedAt, a.Attempts, a.RetryAfter, a.DebounceUntil = record.AgentRunning, &now, a.Attempts+1, nil, time.Time{}
	a.ProcessingTurn = r.turn
	b.Relist(it.ID) // saved once the start returns: listed as running meanwhile
	return r
}

func (r *Reservation) Item() *record.InboxItem { return r.it }

// Turn names the conversation's first turn.
func (r *Reservation) Turn() string { return r.turn }

func (r *Reservation) heldLocked() bool {
	a := r.it.Agent
	return r.b.items[r.it.ID] == r.it && r.it.Open() && a == r.agent && a.State == record.AgentRunning && a.SessionID == "" && a.ProcessingTurn == r.turn
}

// Restore gives the reservation back: nothing was started, and no attempt counts.
func (r *Reservation) Restore(ctx context.Context) {
	b, a := r.b, r.agent
	b.lockAfterClosure(r.it)
	held := r.heldLocked()
	if held {
		a.State, a.StartedAt, a.Attempts, a.RetryAfter, a.ProcessingTurn = r.prevState, r.prevStart, r.prevAttempts, r.prevRetry, r.prevTurn
	}
	b.mu.Unlock()
	if held && b.Save(ctx, []*record.InboxItem{r.it})[r.it.ID] {
		b.core.Logf("inbox: agent for %s: restoring its unstarted queue reservation could not be saved", r.it.ID)
	}
}

// FirstMessage is what the conversation's first message is made from: the item right before the start.
type FirstMessage struct {
	item      record.InboxItem
	autoAgent string
	filed     []record.InboxItem
	timing    *inboxreconcile.Timing
}

// Item is a copy of the item, and AutoAgent the policy for Agents that start on their own.
func (m *FirstMessage) Item() *record.InboxItem { return &m.item }
func (m *FirstMessage) AutoAgent() string       { return m.autoAgent }

// Filed are copies of the readable items of the same chat that were filed.
func (m *FirstMessage) Filed() []record.InboxItem { return m.filed }

func (m *FirstMessage) Timing() *inboxreconcile.Timing { return m.timing }

// FirstMessage checks the item again and begins its turn; nil when it is not to be started now. An earlier start of the
// same pass may have changed its policy: the reservation is released then. hidden says the item may not be read any
// more. draftSeq is the place in the sent messages the turn's drafts are written after. The chat's items filed from
// filedSince on come with it; none for the zero time.
func (r *Reservation) FirstMessage(ctx context.Context, rules ReplyRules, draftSeq int64, known bool, filedSince time.Time) (m *FirstMessage, hidden bool) {
	b, it, a := r.b, r.it, r.agent
	b.lockAfterClosure(it)
	if !r.heldLocked() {
		b.mu.Unlock()
		return nil, false
	}
	key := ""
	switch {
	case b.VisibilityWithMembersExcludedLocked(it, rules.visibility):
		b.mu.Unlock()
		return nil, true
	case b.PolicyTwinLocked(it) == TwinNever || record.ReplyPolicyQueueBlocked(it, rules.policy):
		key = "assistant-inbox_agent.never"
	case !record.ReplyPolicyAllowsQueue(it, record.CompileReplyPolicy(rules.policy)):
		key = "assistant-inbox_agent.reply_policy_blocked"
	case record.ReplyPolicyQueuePending(it, rules.policy):
		b.mu.Unlock()
		r.Restore(ctx)
		return nil, false
	}
	if key != "" {
		w := b.releaseAgentLocked(it, record.HandlingDone, i18n.T(b.UserLang(), key), b.core.Now().UTC(), false)
		b.mu.Unlock()
		if w != nil {
			b.SaveWrites(ctx, []*Write{w}, "the AI twin policy's rechecked queued work")
		}
		return nil, false
	}
	defer b.mu.Unlock()
	m = &FirstMessage{autoAgent: b.policyAutoAgentLocked(it), timing: it.Timing().Begin(it.Last, it.ArrivedOf, it.ArrivedAt, r.turn, it.SuggestSeq)}
	a.BeginTurnDraft(r.turn, draftSeq, known)
	r.version, r.carried, r.seq = record.ReplyPolicyContentVersion(it), a.NotesTold(), it.SuggestSeq
	m.item = inboxread.Clone(*it)
	if chat := it.ChatKey(); !filedSince.IsZero() && chat != "" {
		for _, o := range b.items {
			if o.ID != it.ID && !o.Open() && o.DoneAt != nil && !o.DoneAt.Before(filedSince) && o.MergedInto == "" && o.ChatKey() == chat && !b.VisibilityWithMembersExcludedLocked(o, rules.visibility) {
				m.filed = append(m.filed, inboxread.Clone(*o))
			}
		}
	}
	return m, false
}

// Allowed is the last check before the conversation is started or taken over: the item must be exactly what the first
// message was made from, never a newer snapshot captured after a wait. asked are the settings the message was made
// under. hidden says the item may not be read any more.
func (r *Reservation) Allowed(asked, now assistantwire.InboxAgentConfig, rules ReplyRules) (ok, hidden bool) {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return r.allowedLocked(asked, now, rules)
}

func (r *Reservation) allowedLocked(asked, now assistantwire.InboxAgentConfig, rules ReplyRules) (ok, hidden bool) {
	b, it := r.b, r.it
	hidden = b.VisibilityWithMembersExcludedLocked(it, rules.visibility)
	return r.heldLocked() && record.ReplyPolicyContentVersion(it) == r.version && b.PolicyTwinLocked(it) != TwinNever &&
		!hidden && asked.ReadProfile == now.ReadProfile && asked.Machine == now.Machine &&
		!record.ReplyPolicyQueueBlocked(it, rules.policy) && !record.ReplyPolicyQueuePending(it, rules.policy) &&
		record.ReplyPolicyAllowsQueue(it, record.CompileReplyPolicy(rules.policy)), hidden
}

// Title is the item's title now.
func (r *Reservation) Title() string {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return r.it.Title
}

// Reusable is the conversation of a filed item of the same chat that may go on with this one, reserved in uses; false
// when there is none. sameMachine compares computers, and window is how long ago the item may have been filed.
func (r *Reservation) Reusable(uses *inboxautoagent.ChatSessionReuseTracker, machine string, sameMachine func(a, b string) bool, visibility *assistantwire.InboxVisibilityConfig, window time.Duration, now time.Time) (inboxautoagent.ReusableChatSession, bool) {
	b, it := r.b, r.it
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := inboxautoagent.SelectReusableChatSession(b.items, it.ID, it.ChatKey(), machine, now, window, inboxautoagent.MaxSameChatSessionReuses, sameMachine,
		func(session string) bool { return it.Agent != nil && it.Agent.FoundGone(session) }, uses, b.stops,
		func(o *record.InboxItem) (string, string, string, string, string, time.Time, bool, bool) {
			a := o.Agent
			if o.MergedInto != "" || a == nil {
				return "", "", "", "", "", time.Time{}, o.Open(), false
			}
			var done time.Time
			if o.DoneAt != nil {
				done = *o.DoneAt
			}
			fit := !o.Open() && b.closing.Decision(o) == nil && o.DoneAt != nil && a.SessionID != "" && a.State != record.AgentFailed &&
				(o.Handling == nil || o.Handling.State != record.HandlingFailed) && b.PolicyTwinLocked(o) != TwinNever && !b.VisibilityWithMembersExcludedLocked(o, visibility)
			return o.ID, o.ChatKey(), o.Title, a.MachineID, a.SessionID, done, o.Open(), fit
		})
	return c, ok && uses.TryReserve(c.MachineID(), c.SessionID(), it.ID)
}

// Takeover is what came of moving a conversation to the item.
type Takeover struct {
	from            *record.InboxItem
	refused, hidden bool
}

// From is the filed item the conversation was of, which is to be stored; nil when the conversation was not moved.
func (t Takeover) From() *record.InboxItem { return t.from }

// Refused reports whether the item may not be started at all any more, and Hidden whether that is because it may not be
// read.
func (t Takeover) Refused() bool { return t.refused }
func (t Takeover) Hidden() bool  { return t.hidden }

// TakeOver moves the reusable conversation c to the item, when both still are what they were.
func (r *Reservation) TakeOver(c inboxautoagent.ReusableChatSession, asked, now assistantwire.InboxAgentConfig, rules ReplyRules) Takeover {
	b, it := r.b, r.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok, hidden := r.allowedLocked(asked, now, rules); !ok {
		return Takeover{refused: true, hidden: hidden}
	}
	from, machine, session := b.items[c.SourceItemID()], c.MachineID(), c.SessionID()
	if from == nil || from.Open() || from.DoneAt == nil || from.MergedInto != "" || from.Agent == nil || from.Agent.SessionID != session || from.Agent.MachineID != machine ||
		b.VisibilityWithMembersExcludedLocked(from, rules.visibility) || b.stops.IsSessionBraking(machine, session) ||
		inboxautoagent.SessionSharedByOtherOpen(b.items, "", func(o *record.InboxItem) bool {
			return o.Open() && o.Agent != nil && o.Agent.SessionID == session
		}) {
		return Takeover{}
	}
	a := from.Agent
	a.MachineID, a.SessionID, a.ProcessingTurn, a.Pending, a.Wake, a.TurnRetries = "", "", "", nil, false, 0
	it.Agent.MachineID, it.Agent.SessionID, it.Agent.TurnRetries = machine, session, 0
	b.Relist(from.ID)
	b.Relist(it.ID)
	b.stops.Unsuppress(machine, session)
	return Takeover{from: from}
}

// UndoTakeOver lets the conversation go that could not be told, unless it answered or the item was filed all the same.
func (r *Reservation) UndoTakeOver(session string) (progressed bool) {
	b, it := r.b, r.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if it.SuggestSeq != r.seq || !it.Open() {
		return true
	}
	if a := it.Agent; a != nil && a.SessionID == session && a.ProcessingTurn == r.turn {
		a.MachineID, a.SessionID = "", ""
		a.Lost = append(a.Lost, session)
		b.Relist(it.ID)
	}
	return false
}

// Started is what follows from a start.
type Started struct {
	recorded, tell bool
	stop           *inboxautoagent.HardBrakeTarget
}

// Recorded reports whether the item goes on in the conversation; false when it was filed or begun again meanwhile.
func (s Started) Recorded() bool { return s.recorded }

// Tell reports whether the conversation is owed notes that came meanwhile.
func (s Started) Tell() bool { return s.tell }

// Stop is the new conversation of an item that was filed meanwhile; nil for none.
func (s Started) Stop() *inboxautoagent.HardBrakeTarget { return s.stop }

// Started records the conversation the item is processed in now. reused says it is one of an earlier item, and card is
// the tone card its first message carried.
//
// There is no rollback: the start had its effect on a machine. Undone, the next pass would start a second conversation
// with a fresh attempt budget, and the live one's suggestion would find no item. The row catches up at the next save.
func (r *Reservation) Started(ctx context.Context, machine, session string, reused bool, card proto.ToneCardRef) Started {
	return r.end(ctx, func(a *record.InboxAgent) (tell bool) {
		b, it := r.b, r.it
		a.State, a.MachineID, a.SessionID, a.ToneCard = record.AgentRunning, machine, session, card
		a.TurnRetries = 0
		a.ClearDeliveryBackoff()
		// The first message carried the notes pending when it was made; those told since still go.
		a.Pending = inboxreconcile.KeepToldSince(a.Pending, a.NotesTold(), r.carried)
		if tell = a.HasReadyPending(); !tell {
			a.Wake = false
		}
		a.Lost = inboxreconcile.TrimLostSessions(a.Lost)
		b.NoteHandlingLocked(it, machine, session, reused)
		if !reused || it.SuggestSeq == r.seq {
			it.SetHandling(record.HandlingLooking, "", b.core.Now())
		}
		return tell
	}, machine, session, reused)
}

// Failed records a start that failed or whose answer was lost. next says when to try again after so many attempts, or
// why not to.
func (r *Reservation) Failed(ctx context.Context, next func(attempts int) (retryAt *time.Time, reason string)) {
	r.end(ctx, func(a *record.InboxAgent) bool {
		// A note queued during the call must not reset an unknown start's backoff.
		a.Attempts = max(a.Attempts, r.prevAttempts+1)
		if a.StartFailed(next(a.Attempts)); a.State == record.AgentFailed {
			r.b.FailHandlingLocked(r.it, a.Error, r.b.core.Now())
		}
		return false
	}, "", "", false)
}

func (r *Reservation) end(ctx context.Context, settle func(*record.InboxAgent) bool, machine, session string, reused bool) Started {
	b, it := r.b, r.it
	var out Started
	b.lockAfterClosure(it)
	a := it.Agent
	live := b.items[it.ID] == it
	current := live && a == r.agent && a.ProcessingTurn == r.turn
	// A note that asks for work while the start was on its way queued the item again (no conversation yet): the
	// conversation that started is that work, and the note goes into it (#5366).
	waiting := current && (a.State == record.AgentRunning || a.State == record.AgentQueued && a.Wake && a.SessionID == "")
	switch {
	case waiting && it.Open() && (a.SessionID == "" || reused && a.SessionID == session):
		out.recorded, out.tell = true, settle(a)
	case live && !it.Open():
		if session != "" && !reused {
			t := inboxautoagent.NewHardBrakeTarget(it.ID, "closed", machine, session, "", "")
			out.stop = &t
		}
		if current && a.SessionID == "" && a.State == record.AgentRunning && a.NotesTold() == r.carried && it.SuggestSeq == r.seq {
			it.RetireTurn(false)
		}
	default:
		b.mu.Unlock()
		return out
	}
	b.mu.Unlock()
	if b.Save(ctx, []*record.InboxItem{it})[it.ID] {
		b.core.Logf("inbox: agent for %s: its start could not be saved; the live state stays until the next save", it.ID)
	}
	return out
}

// NoteHandlingLocked says once on the item's history that the conversation processes it. The caller holds mu.
func (b *Book) NoteHandlingLocked(it *record.InboxItem, machine, session string, reused ...bool) {
	if slices.ContainsFunc(it.Chain, func(e record.InboxChainEntry) bool {
		return e.Kind == record.ChainHandling && e.LinksTo(machine, session)
	}) {
		return
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainHandling, Detail: machine, Text: i18n.T(b.UserLang(), inboxcontext.HandlingChainKey(reused)),
		Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: machine, SessionID: session}})
}
