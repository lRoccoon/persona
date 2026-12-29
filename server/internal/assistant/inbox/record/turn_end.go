package record

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// LinksTo reports whether the entry leads to that conversation.
func (e InboxChainEntry) LinksTo(machine, session string) bool {
	return e.Link != nil && e.Link.Type == LinkSession && e.Link.MachineID == machine && e.Link.SessionID == session
}

// LinksAgent reports whether that Agent was started for the item.
func (it *InboxItem) LinksAgent(machine, session string) bool {
	return slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool { return e.Kind == ChainAgent && e.LinksTo(machine, session) })
}

// AgentStopKnown reports whether sess is an Agent of the item, and whether the end of its latest turn is told already.
func (it *InboxItem) AgentStopKnown(sess proto.Session) (linked, known bool) {
	return inboxreconcile.AgentStopDuplicate(it.Chain,
		func(e InboxChainEntry) bool { return e.LinksTo(sess.MachineID, sess.SessionID) },
		func(e InboxChainEntry) (*time.Time, bool) { return e.TurnAt, e.Kind == ChainAgent },
		func(e InboxChainEntry) (*time.Time, bool) { return e.TurnAt, e.Kind == ChainAgentStopped },
		sess.UpdatedAt)
}

// AgentStopAt is the time its history shows for the end of sess's turn: never before the entry above it.
func (it *InboxItem) AgentStopAt(sess proto.Session, now time.Time) time.Time {
	var last time.Time
	if n := len(it.Chain); n > 0 {
		last = it.Chain[n-1].At
	}
	return inboxreconcile.AgentStopDisplayTime(sess.UpdatedAt, last, now)
}

// AgentStoppedNote tells the conversation how an Agent's turn ended.
func AgentStoppedNote(sess proto.Session, detail string, failed bool) InboxNote {
	return InboxNote{Name: prompts.NoteAgentStopped, Text: detail, Failed: failed, Machine: sess.MachineID, Session: sess.SessionID}
}

// ContinueNote asks the conversation to take its interrupted turn again.
func ContinueNote() InboxNote { return InboxNote{Name: prompts.NoteContinue} }

// Escalates reports whether its new messages are to be processed by a conversation: twin is what the user's policy says
// of the item (never, first or neither), and asked that the user named the item.
func (it *InboxItem) Escalates(policy ReplyPolicySpec, raw *assistantwire.InboxReplyPolicyConfig, twin string, never, first, asked bool, since time.Time) bool {
	a := it.Agent
	if it.VisibilityExcluded || !it.Open() || it.ExternallyRouted() || it.Context == "" ||
		a != nil && (a.Of == it.Last && !a.InterruptedByDisable || a.SavingRetry()) {
		return false
	}
	var of, session string
	var started, wake, ready bool
	if a != nil {
		of, session, started, wake, ready = a.Of, a.SessionID, a.StartedAt != nil, a.Wake, a.HasReadyPending()
	}
	return !inboxreconcile.EscalationSkipped(it.Source, it.Kind, it.Last, a != nil, of, session,
		false, started, wake, ready, it.Handling != nil && it.Handling.State == HandlingLooking,
		never, first, ReplyPolicyQueueBlocked(it, raw), ReplyPolicyQueuePending(it, raw), ReplyPolicyAllowsQueue(it, policy),
		it.HandlesNewMessages(), it.Tiered(), it.Handled(), it.Tier == TierAction, inboxautoagent.ShouldAutoEscalate(it.ResponseTier, twin, it.HandlesNewMessages(), asked),
		it.UpdatedAt.After(since))
}

// TakeNewMessages queues its new messages for the conversation. A chat that is still being written in may be waited for:
// cooldown is how long its last exchange still counts.
func (it *InboxItem) TakeNewMessages(cfg assistantwire.InboxAgentConfig, cooldown time.Duration, asked bool, now time.Time) {
	it.ResetFollowChecks()
	if it.Agent == nil {
		it.Agent = &InboxAgent{State: AgentQueued}
	}
	a := it.Agent
	a.Of, a.Task, a.Reason, a.TurnRetries = it.Last, it.Summary, it.Reason, 0
	it.FlushWakes(now)
	note := InboxNote{Name: prompts.NoteNewMessages, Context: it.Context}
	others := slices.ContainsFunc(a.Pending, func(n InboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages })
	pending, until, merged := inboxautoagent.PlanChatMessageNote(a.Pending, note,
		func(n InboxNote) bool { return !n.Deferred && n.Name == prompts.NoteNewMessages },
		others, asked, it.Kind, it.Lark != nil, it.Lark != nil && it.Lark.IsGroup,
		it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil,
		cooldown, it.UpdatedAt, it.ArrivedAt, now, cfg)
	a.Pending = pending
	if merged {
		a.NoteMerged()
		it.WakeConversation(now)
	} else {
		it.Tell(note, true, now)
	}
	a.DebounceUntil = until
	it.Timing().Queue(it.Last, !until.IsZero())
	it.SetHandling(HandlingLooking, "", now)
}

// TurnOpen reports whether the turn of its conversation is to be looked at, or its start is to be queued again: it was
// lost when the conversation is still not known after expiry.
func (it *InboxItem) TurnOpen(now, expiry time.Time) (inspect, requeue bool) {
	a, h := it.Agent, it.Handling
	if !it.Open() || a == nil || a.SavingRetry() || now.Before(a.DebounceUntil) {
		return false, false
	}
	agent := h != nil && h.State == HandlingAgent
	return inboxreconcile.ClassifyTurn(a.DeferredAt != nil, agent, a.DeferredAt != nil && it.DeferredAgentStop(), a.SessionID != "", a.State == AgentRunning,
		h != nil && h.State == HandlingLooking, agent && a.HasRetryNote(), a.StartedAt, expiry)
}

// MoreThanNewMessages reports whether notes hold anything but new messages, which alone a quiet chat may wait for.
func MoreThanNewMessages(notes []InboxNote) bool {
	return slices.ContainsFunc(notes, func(n InboxNote) bool { return n.Name != prompts.NoteNewMessages })
}

// DropClosedNotes leaves a filed item's conversation only the word that it was closed; it reports whether that changed
// anything.
func (it *InboxItem) DropClosedNotes() bool {
	a := it.Agent
	kept, dropped := inboxreconcile.FilterClosedPendingNotes(a.Pending, func(n InboxNote) bool { return n.Name == prompts.NoteClosed })
	if !inboxreconcile.ClosedAgentNeedsCleanup(len(a.Pending), dropped, it.Handled(), a.Wake, a.WakeSlot, a.DeferredAt != nil, !a.DebounceUntil.IsZero()) {
		return false
	}
	a.Pending, a.Wake, a.DeferredAt, a.WakeSlot, a.DebounceUntil = kept, false, nil, false, time.Time{}
	return true
}

// AgentStartedNote tells the conversation that an Agent works for the item now.
func AgentStartedNote(text string, edited, auto bool, machine, session string, continued bool) InboxNote {
	return InboxNote{Name: prompts.NoteAgentStarted, Text: text, Edited: edited, AutoStarted: auto, Machine: machine, Session: session, Continued: continued}
}
