package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Tell queues a note for the item's processing conversation; wake has it take a turn for it.
func (it *InboxItem) Tell(n InboxNote, wake bool, now time.Time) {
	if it.Agent == nil {
		return
	}
	it.Agent.QueueNote(n)
	if wake {
		it.WakeConversation(now)
	}
}

// WakeConversation has the processing conversation take a turn, without adding a note. A wake also consumes an
// off-transition interruption: this turn, rather than another escalation for the same Last, owns the recovery.
func (it *InboxItem) WakeConversation(now time.Time) {
	a := it.Agent
	a.Wake = true
	a.InterruptedByDisable = false
	if h := it.Handling; h != nil && h.State != HandlingLooking {
		a.Back = h.State
	}
	t := now.UTC()
	a.StartedAt = &t
	a.DebounceUntil = time.Time{}
	if a.SessionID == "" {
		a.State, a.Attempts, a.RetryAfter, a.Error = AgentQueued, 0, nil, ""
	}
}

// DropWakes discards held work when handling fails or closes; informational notes already eligible for delivery keep
// their existing behavior.
func (it *InboxItem) DropWakes() {
	a := it.Agent
	if a == nil {
		return
	}
	a.Pending = inboxreconcile.DropNotes(a.Pending,
		func(n InboxNote) bool { return !n.Deferred && !n.Retry && n.Name != prompts.NoteContinue },
		func(n InboxNote) {
			if n.Name == prompts.NoteTaskEvent && n.TaskID != "" {
				it.ForgetTaskEvent(n.TaskID)
			}
		})
	a.DeferredAt, a.WakeSlot = nil, false
}

// SentNote tells a conversation that its reply went out, and with which words.
func (a *InboxSuggestionAttempt) SentNote() InboxNote {
	return InboxNote{Name: prompts.NoteSent, Text: a.Text, Edited: a.Text != a.Proposal.Text}
}

// ResetFollowChecks starts the count of looks at what the item waits for again.
func (it *InboxItem) ResetFollowChecks() {
	if it.Follow != nil {
		it.Follow.Checks, it.Follow.Due = 0, false
	}
}

// DefaultFollow looks again at the default time when the other side has not answered.
func DefaultFollow(now time.Time) *assistantwire.InboxFollow {
	at := inboxfollowadapt.DefaultFollow("", instant.At(now)).CheckAt
	return &assistantwire.InboxFollow{CheckAt: &at}
}

// ConfirmedEntry says the user confirmed a suggestion, and whether they changed its text.
func ConfirmedEntry(l i18n.Lang, text string, edited bool, now time.Time) InboxChainEntry {
	return InboxChainEntry{Kind: ChainConfirmed, At: now.UTC(), Text: inboxreconcile.ConfirmedChainText(l, edited), Detail: text, Edited: edited}
}

// SentEntry says Persona sent a message for the item. The message is at the end of its chat or thread when the source
// has one (where a reply lands), else at the source.
func (it *InboxItem) SentEntry(l i18n.Lang, at time.Time) InboxChainEntry {
	link := SourceLink(it)
	if it.Mail != nil && len(it.Mail.UIDs) > 0 {
		link = &InboxChainLink{Type: LinkSource, UID: it.Mail.UIDs[len(it.Mail.UIDs)-1]}
	} else if it.Lark != nil && it.Last != "" {
		link = &InboxChainLink{Type: LinkSource, Position: it.Last}
	}
	key := inboxcontext.SentChainKey(it.Lark != nil, it.Mail != nil, it.Doc != nil || it.Moment != nil || it.Connector != nil)
	return InboxChainEntry{Kind: ChainSent, At: at.UTC(), Text: i18n.T(l, "assistant-inbox_chain."+key), Link: link}
}

// OwnSentNote tells a conversation that the user replied with their own words.
func OwnSentNote(text string) InboxNote { return InboxNote{Name: prompts.NoteSent, Text: text} }
