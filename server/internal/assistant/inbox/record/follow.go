package record

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/prompts"
)

// TierNoise is the tier of what the user need not see, and ViaAgent marks an entry an Agent wrote.
const (
	TierNoise = "noise"
	ViaAgent  = "agent"
)

// FollowUpAskChecks is how many consecutive looks with nothing new send the matter back to the user.
const FollowUpAskChecks = 3

// CheckDue reports whether it is an open matter waiting for its scheduled look, with no suggestion already waiting for
// the user, that a conversation looked at last.
func (it *InboxItem) CheckDue(now time.Time) bool {
	return it.Open() && it.Handling != nil && it.Handling.State == HandlingWaiting && it.Follow != nil &&
		it.Follow.CheckAt != nil && !it.Follow.CheckAt.After(now) && CurrentSuggestion(it) == nil &&
		(it.Agent != nil && it.Agent.Of == it.Last || it.HasExternalReviewHistory() && (it.Agent == nil || it.Agent.SessionID == ""))
}

// HeldWakeSince is since when its conversation has a held wake to be told; nil for none.
func (it *InboxItem) HeldWakeSince() *time.Time {
	a := it.Agent
	if !it.Open() || a == nil || a.SavingRetry() || a.SessionID == "" || a.DeferredAt == nil || !slices.ContainsFunc(a.Pending, func(n InboxNote) bool { return n.Deferred }) {
		return nil
	}
	return a.DeferredAt
}

// NextCheck is when its conversation looks at it again on its own; nil when that is the user's now.
func (it *InboxItem) NextCheck() *time.Time {
	if it.Agent == nil || it.Agent.SessionID == "" || it.Follow.Checks >= FollowUpAskChecks {
		return nil
	}
	return it.Follow.CheckAt
}

// CheckNote asks the conversation to look at what it waits for.
func (it *InboxItem) CheckNote() InboxNote {
	return InboxNote{Name: prompts.NoteCheck, Who: it.Follow.Who, Next: it.Follow.Next, Checks: it.Follow.Checks}
}

// ResumeWaiting ends a turn that came from waiting without a suggestion. The matter stays scheduled: 72 hours for the
// wait for a to-do, 24 otherwise, unless it has a time.
func (it *InboxItem) ResumeWaiting(now time.Time) {
	if it.Follow == nil {
		it.Follow = DefaultFollow(now)
	} else if it.Follow.CheckAt == nil {
		at := inboxfollowadapt.DefaultFollow(it.Follow.TargetKind, instant.At(now)).CheckAt
		it.Follow.CheckAt = &at
	}
	if it.Agent != nil {
		it.Agent.Wake, it.Agent.TurnRetries = false, 0
	}
	it.SetHandling(HandlingWaiting, "", now)
}

// WakeForRetry resumes processing after the linked Agent stopped or was found missing.
func (it *InboxItem) WakeForRetry(now time.Time) {
	it.WakeConversation(now)
	it.Agent.Back = ""
	it.SetHandling(HandlingLooking, "", now)
	if slices.ContainsFunc(it.Agent.Pending, func(n InboxNote) bool { return n.Retry && n.Deferred }) {
		it.Agent.DeferRetry(now, true)
	}
}

// RetryNote is what the user's request to try again tells the conversation.
func RetryNote(text string) InboxNote {
	return InboxNote{Name: prompts.NoteInstructed, Retry: true, Text: text}
}

// Starting reports whether its conversation is being started and is not known yet.
func (it *InboxItem) Starting() bool {
	return it != nil && it.Open() && it.Agent != nil && it.Agent.State == AgentRunning && it.Agent.SessionID == ""
}

// AutoStart is when the Agent it suggests starts on its own.
func (it *InboxItem) AutoStart() (time.Time, bool) {
	if g := it.Suggestion; it.Open() && g.startsAlone() && g.AutoStartAt != nil {
		return *g.AutoStartAt, true
	}
	return time.Time{}, false
}

func (g *InboxSuggestion) startsAlone() bool {
	return g != nil && g.Kind == SuggestAgent && !g.Handback && g.Conversation == nil
}

// StartsAlone reports whether it suggests an Agent that may start on its own.
func (it *InboxItem) StartsAlone() bool { return it.Suggestion.startsAlone() }

// QuietEnd is when a chat that is still being written in may be told to its conversation.
func (it *InboxItem) QuietEnd() (time.Time, bool) {
	if !it.Open() || it.Agent == nil {
		return time.Time{}, false
	}
	return it.Agent.DebounceUntil, !it.Agent.DebounceUntil.IsZero()
}

// DeliveryEnd is when a delivery that failed is tried again.
func (it *InboxItem) DeliveryEnd() (time.Time, bool) {
	if a := it.Agent; it.Open() && !it.VisibilityExcluded && a != nil && a.SessionID != "" && a.Wake && a.HasReadyPending() {
		return a.DeliveryHeldUntil()
	}
	return time.Time{}, false
}

// OwesNotes reports whether its conversation is due a delivery; quiet says whether its chat may be waited for.
func (it *InboxItem) OwesNotes(now time.Time, quiet bool) bool {
	a := it.Agent
	return !it.VisibilityExcluded && a != nil && a.SessionID != "" &&
		inboxreconcile.DeliverPendingEligible(it.Open(), len(a.Pending), a.HasReadyPending(),
			slices.ContainsFunc(a.Pending, func(n InboxNote) bool { return n.Name != prompts.NoteClosed }),
			slices.ContainsFunc(a.Pending, func(n InboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages }),
			it.Handled(), a.Wake, a.WakeSlot, a.DeferredAt != nil, !a.DebounceUntil.IsZero(), a.DeliveryDue(now),
			inboxautoagent.ChatDebounceReady(a.DebounceUntil, now, quiet))
}
