package ledger

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AutoStart is a suggested Agent that starts on its own at a time, unless the user answers first.
type AutoStart struct {
	id      string
	version int
	at      time.Time
}

func (a AutoStart) ID() string    { return a.id }
func (a AutoStart) At() time.Time { return a.at }

// AutoStartsPlanned are all of them, the times quiet chats may be told, and how many Agents that started on their own
// run.
func (b *Book) AutoStartsPlanned() (planned []AutoStart, quietEnds []time.Time, running int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if !it.Open() {
			continue
		}
		if b.acting[it.ID] || it.Handling != nil && it.Handling.State == record.HandlingAgent && it.Agent != nil && it.Agent.AutoAgentNotify != nil {
			running++
		}
		if at, ok := it.AutoStart(); ok {
			planned = append(planned, AutoStart{id: it.ID, version: it.Suggestion.Version, at: at})
		}
		if at, ok := it.QuietEnd(); ok {
			quietEnds = append(quietEnds, at)
		}
	}
	return planned, quietEnds, running
}

// BeginAutoStart takes the suggestion for its Agent, as if the user had confirmed it. One the settings, a policy or what
// may be read does not allow now is paused instead. Once it says ok the caller starts the Agent and calls EndAutoStart.
func (b *Book) BeginAutoStart(ctx context.Context, s AutoStart, cfg assistantwire.InboxAgentConfig, rules ReplyRules, now time.Time, loc *time.Location) (it *record.InboxItem, taken record.InboxSuggestion, ok bool) {
	b.mu.Lock()
	it = b.items[s.id]
	if it == nil || !it.Open() || b.acting[s.id] || it.Handling != nil && it.Handling.State == record.HandlingAgent {
		b.mu.Unlock()
		return nil, taken, false
	}
	if at, planned := it.AutoStart(); !planned || it.Suggestion.Version != s.version || at.After(now) {
		b.mu.Unlock()
		return nil, taken, false
	}
	g, lastAuto := it.Suggestion, ""
	if it.Agent != nil {
		lastAuto = it.Agent.AutoStartOf
	}
	allowed, pause := inboxautoagent.AllowsAutoStartForTierAt(cfg, b.policyAutoAgentLocked(it), it.ResponseTier, now, loc)
	blocked, paused := inboxautoagent.EvaluateAutoStartBlocked(allowed, b.PolicyTwinLocked(it) == TwinNever, b.VisibilityWithMembersExcludedLocked(it, rules.visibility),
		record.LegacyReplyActionGate(it, g, rules.policy) != nil,
		record.VerifyReplyPolicySuggestion(it, g, nil, record.CompileReplyPolicy(rules.policy)) != nil, pause, it.Last, lastAuto)
	w := BeginWrite(it)
	if blocked {
		g.AutoStartAt, g.AutoStartPaused = nil, paused
		b.Settle(w)
		b.mu.Unlock()
		b.SaveWrites(ctx, []*Write{w}, "clearing blocked auto-start")
		return nil, taken, false
	}
	taken = *g
	it.ResetFollowChecks()
	if it.Agent == nil {
		it.Agent = &record.InboxAgent{State: record.AgentSkipped}
	}
	it.Suggestion, it.ReplyInstruction = nil, nil
	if it.Agent.State == record.AgentDrafted {
		it.Agent.State = record.AgentSkipped
	}
	it.Agent.AutoStartOf, it.Agent.AutoAgentNotify = it.Last, &record.InboxAutoAgentNotify{TriggerVersion: taken.Version}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainConfirmed, At: now.UTC(), Via: record.ViaAssistant, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.auto_started_agent"), Detail: taken.Text})
	b.Settle(w)
	b.acting[s.id] = true
	b.mu.Unlock()
	if b.SaveWrites(ctx, []*Write{w}, "auto-starting its Agent")[s.id] || w.Undone() {
		b.EndAutoStart(s.id)
		return nil, taken, false
	}
	return it, taken, true
}

// EndAutoStart says that the start is over, however it ended.
func (b *Book) EndAutoStart(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.acting, id)
}

// LinkedAgent reports whether the item has that Agent, and when its last turn ended.
func (b *Book) LinkedAgent(it *record.InboxItem, machine, session string) (linked bool, stopped *time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return it.LinksAgent(machine, session), inboxreconcile.LatestTurnAt(it.Chain, func(e record.InboxChainEntry) (*time.Time, bool) {
		return e.TurnAt, e.Kind == record.ChainAgentStopped && e.LinksTo(machine, session)
	})
}

// ItemConversation is the conversation that processes the item.
func (b *Book) ItemConversation(it *record.InboxItem) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return it.Agent.SessionID
}

// MayStartAgent checks the confirmed suggestion g right before its Agent is started or told: reading the settings can
// block. An Agent that starts on its own is given up when the item was answered meanwhile (aborted), and its suggestion
// comes back paused, listed in out, when the settings do not allow it now.
func (b *Book) MayStartAgent(ctx context.Context, it *record.InboxItem, g *record.InboxSuggestion, auto bool, cfg assistantwire.InboxAgentConfig, rules ReplyRules, now time.Time, loc *time.Location) (aborted bool, out record.InboxItem, err error) {
	b.mu.Lock()
	if auto {
		allowed, pause := inboxautoagent.AllowsAutoStartForTierAt(cfg, b.policyAutoAgentLocked(it), it.ResponseTier, now, loc)
		live := b.items[it.ID] == it && it.Open()
		if !live || !cfg.Enabled || !allowed {
			if it.Agent != nil {
				it.Agent.AutoAgentNotify = nil
			}
			if !live {
				b.mu.Unlock()
				return true, record.InboxItem{}, nil
			}
			if !cfg.Enabled {
				b.releaseAgentLocked(it, record.HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), now, false)
			} else if it.Suggestion == nil && it.SuggestSeq == g.Version {
				restored := *g
				restored.AutoStartAt, restored.AutoStartPaused = nil, pause
				it.Suggestion = &restored
			}
			out = it.Listed()
			b.mu.Unlock()
			b.Save(ctx, []*record.InboxItem{it})
			return true, out, nil
		}
	}
	defer b.mu.Unlock()
	if b.VisibilityWithMembersExcludedLocked(it, rules.visibility) || auto && b.PolicyTwinLocked(it) == TwinNever {
		return false, out, record.ErrCannotReply
	}
	if err := record.LegacyReplyActionGate(it, g, rules.policy); err != nil {
		return false, out, err
	}
	if record.VerifyReplyPolicySuggestion(it, g, nil, record.CompileReplyPolicy(rules.policy)) != nil {
		return false, out, record.ErrReplyPolicyBlocked
	}
	return false, out, nil
}

// AgentStart is how starting an Agent, or going on with one, ended: err is why it did not.
type AgentStart struct {
	auto, continued  bool
	machine, session string
	turn             *time.Time
	text             string
	edited           bool
	err              error
}

// NewAgentStart describes it. turn is the end of the Agent's turn before, when it goes on; text is what it was told.
func NewAgentStart(auto, continued bool, machine, session string, turn *time.Time, text string, edited bool, err error) AgentStart {
	return AgentStart{auto: auto, continued: continued, machine: machine, session: session, turn: turn, text: text, edited: edited, err: err}
}

// AgentStartEnd is what follows from it.
type AgentStartEnd struct {
	item   record.InboxItem
	stop   *inboxautoagent.HardBrakeTarget
	notify *assistantwire.Notification
}

func (e AgentStartEnd) Item() record.InboxItem { return e.item }

// Stop is an Agent that started on its own for an item that was answered meanwhile; nil for none. Nothing is stored then.
func (e AgentStartEnd) Stop() *inboxautoagent.HardBrakeTarget { return e.stop }

// Notify is what the user is told; nil for nothing.
func (e AgentStartEnd) Notify() *assistantwire.Notification { return e.notify }

// AgentStartEnded records it on the item. own is the item's conversation when the start began: without one nobody
// recorded the start. on says whether items are handled by conversations at all.
func (b *Book) AgentStartEnded(ctx context.Context, it *record.InboxItem, own string, s AgentStart, on bool, now time.Time) AgentStartEnd {
	var e AgentStartEnd
	b.mu.Lock()
	l := b.UserLang()
	machine, session := s.machine, s.session
	if latest := it.LatestAgentLink(); s.err == nil && !s.continued && latest != nil {
		machine, session = cmp.Or(latest.MachineID, machine), latest.SessionID
	}
	switch {
	case s.err != nil:
		reason := inboxreconcile.FormatAgentConfirmFailureReason(l, s.continued, s.err)
		if s.auto && it.Agent != nil && it.Agent.AutoAgentNotify != nil {
			n := inboxautoagent.BuildFailedNotification(l, it.ID, it.Title, reason, cmp.Or(it.Agent.MachineID, machine), it.Agent.SessionID, it.Agent.AutoAgentNotify.TriggerVersion)
			e.notify, it.Agent.AutoAgentNotify = &n, nil
		}
		b.FailHandlingLocked(it, reason, now)
	case s.auto && (b.items[it.ID] != it || !it.Open()):
		if it.Agent != nil {
			it.Agent.AutoAgentNotify = nil
		}
		if session != "" {
			t := inboxautoagent.NewHardBrakeTarget(it.ID, "self_replied", "", "", machine, session)
			e.stop = &t
		}
	default:
		if s.continued {
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgent, At: now.UTC(), TurnAt: s.turn, Text: inboxreconcile.AgentConfirmText(l, true, s.text), Detail: s.text,
				Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: machine, SessionID: session}})
			t := now.UTC()
			it.Agent.StartedAt = &t
		} else if own == "" { // no conversation recorded the start: the history still says it
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgent, At: now.UTC(), Text: inboxreconcile.AgentConfirmText(l, false, s.text)})
		}
		if session != "" {
			b.stops.Unsuppress(machine, session)
		}
		if a := it.Agent; a != nil && !s.auto {
			a.AutoAgentNotify = nil
		} else if a != nil && a.AutoAgentNotify != nil {
			a.AutoAgentNotify.MachineID, a.AutoAgentNotify.SessionID = cmp.Or(machine, a.AutoAgentNotify.MachineID), session
		}
		it.SetHandling(record.HandlingAgent, "", now)
		it.Tell(record.AgentStartedNote(s.text, s.edited, s.auto, machine, session, s.continued), false, now)
	}
	if !on && e.stop == nil {
		b.releaseAgentLocked(it, record.HandlingFailed, i18n.T(l, "assistant-inbox_agent.disabled"), now, false)
	}
	e.item = it.Listed()
	b.mu.Unlock()
	if e.stop == nil {
		b.Save(ctx, []*record.InboxItem{it})
	}
	return e
}
