package record

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const recapMax = 600

// TitleByAssistant is title_by for a title the processing conversation gave.
const TitleByAssistant = "assistant"

// AgentStarting reports whether the item's Agent is being started and does not know its conversation yet.
func (it *InboxItem) AgentStarting() bool {
	return it != nil && it.Open() && it.Agent != nil && it.Agent.State == AgentRunning && it.Agent.SessionID == ""
}

// HandedTo finds what conversation sid is to the item with this id (nil for none): the one processing it (no ref), or
// one it was handed to. refusal tells any other conversation to answer in the chat instead.
func HandedTo(it *InboxItem, id, sid string) (ref *assistantwire.SessionRef, refusal string) {
	if it == nil {
		return inboxreconcile.ResolveHandedItem(id, false, false, false, nil)
	}
	return inboxreconcile.ResolveHandedItem(id, true, it.Open(), sid != "" && it.Agent != nil && it.Agent.SessionID == sid,
		inboxreconcile.HandoffTo(it.CurrentHandoffs(), sid))
}

// TakesTitle reports whether the processing conversation may name the item. Grouped events keep their connector block
// too, so Group / Lark identify the chat; connector threads and source-titled items keep their title.
func (it *InboxItem) TakesTitle() bool {
	return (it.Group != nil || it.Lark != nil) && it.Mail == nil && it.Doc == nil && it.Moment == nil
}

// Describe keeps what a conversation says the item is about; what is empty stays as it is.
func (it *InboxItem) Describe(recap, title, summary string) {
	if r := strings.TrimSpace(recap); r != "" {
		it.Recap = textfmt.Clip(r, recapMax)
	}
	if t := strings.TrimSpace(title); t != "" && it.TakesTitle() {
		it.Title, it.TitleBy = textfmt.Clip(textfmt.OneLine(t), 40), TitleByAssistant
	}
	if s := strings.TrimSpace(summary); s != "" {
		it.Summary, it.TitleBy = textfmt.Clip(textfmt.OneLine(s), 80), TitleByAssistant
	}
}

// EndTurnUnanswered ends a turn that offers nothing new to confirm: the item goes back to where it was.
func (it *InboxItem) EndTurnUnanswered(now time.Time) {
	if !it.Open() || it.Handling == nil || it.Handling.State != HandlingLooking {
		return
	}
	back := inboxreconcile.ResolveRecapOnlyBackState(it.Agent.Back, it.Suggestion != nil, HandlingLooking, HandlingFailed, HandlingDone)
	it.Agent.Wake = false
	if back != HandlingWaiting {
		it.SetHandling(back, "", now)
		return
	}
	agentStopped := len(it.Chain) > 0 && it.Chain[len(it.Chain)-1].Kind == ChainAgentStopped
	it.ResumeWaiting(now)
	if agentStopped {
		// The stop turn's recap consumed its restoration point; later turns must not restore it again.
		it.Agent.Back = ""
	}
}

// BindProposal makes g the item's next suggestion: its version, what it answers, who made it and under which policy. from
// is the conversation the item was handed to, nil for the one processing it.
func (it *InboxItem) BindProposal(g *InboxSuggestion, from *assistantwire.SessionRef, decision *InboxReplyPolicySnapshot, policy *assistantwire.InboxReplyPolicyConfig, now time.Time) {
	for i := range it.Handoffs {
		if h := &it.Handoffs[i]; from != nil && h.MachineID == from.MachineID && h.SessionID == from.SessionID {
			h.PendingSuggestion = false
		}
	}
	if LegacySuggestion(it) != nil {
		it.SuggestSeq = max(it.SuggestSeq, 1)
	}
	g.Version, g.At, g.SourceOf = it.SuggestSeq+1, now, SuggestionReplyTarget(it)
	if g.ReplyPolicy = CloneReplyPolicySnapshot(decision); decision != nil {
		it.ReplyPolicy = CloneReplyPolicySnapshot(decision)
	}
	if from != nil {
		conversation, owner := *from, *from
		g.Conversation, g.Owner = &conversation, &owner
	} else if a := it.Agent; a != nil {
		g.Owner = &assistantwire.SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
		if seq, known := a.TurnDraftSeq(); known && g.Kind == SuggestReply {
			g.DraftSeq, g.DraftSeqKnown = seq, true
		}
	}
	if it.ExternalReview != nil && g.Kind != SuggestReply && g.Kind != SuggestAgent {
		// The reviewer is provenance, never a reply target for a task.
		g.Conversation, g.SourceOf = nil, it.ExternalReview.EventKey
	}
	SnapshotReplyPolicy(g, it, policy)
	if g.Kind == SuggestReply && !g.Handback {
		g.MailTarget = MailTargetOf(it.Mail)
	}
}

func sameReplyAuthorization(a, b *InboxSuggestion) bool {
	return a != nil && b != nil && a.ReplyCategory == b.ReplyCategory && a.ReplyMode == b.ReplyMode &&
		a.ReplyClassifiedOf == b.ReplyClassifiedOf && a.ReplyPolicyRev == b.ReplyPolicyRev && a.ReplyReviewed == b.ReplyReviewed &&
		a.ReplyInstruction == b.ReplyInstruction && a.ReplyPublicationFailed == b.ReplyPublicationFailed &&
		a.OnDemand == b.OnDemand && a.ReplyPublicationPending == b.ReplyPublicationPending &&
		SameReplyPolicyBinding(a.ReplyPolicy, b.ReplyPolicy)
}

// SamePendingReply reports whether g is the reply the item already offers: it keeps its card, its version and any
// failed or uncertain attempt.
func (it *InboxItem) SamePendingReply(g *InboxSuggestion) bool {
	current := CurrentSuggestion(it)
	if current != nil {
		if a := SuggestionAttempt(it, current.Version); a != nil && a.Proposal != nil {
			actual := *a.Proposal
			actual.Text = a.Text
			if !SameReplySuggestion(&actual, g, false) {
				return false
			}
			// An uncertain physical operation keeps its card and send identity even across reclassification. A known-none
			// failed attempt, like a card never attempted, may be replaced by a freshly authorized snapshot.
			return a.Status == SuggestionUnknown || a.Status == SuggestionSending || sameReplyAuthorization(&actual, g)
		}
	}
	return SameReplySuggestion(current, g, false) && sameReplyAuthorization(current, g)
}

// KeepLinks gives the reply that stays the links of the same one handed in again, unless it has some or was sent.
func (it *InboxItem) KeepLinks(links []assistantwire.InboxSuggestionLink) {
	if g := it.Suggestion; g != nil && len(g.Links) == 0 && len(links) > 0 && SuggestionAttempt(it, g.Version) == nil {
		g.Links = links
	}
}

// ReadyFor tells the user of an Agent's end once a suggestion for them follows it; a suggestion with nothing for the user
// ends that. ready is false when there is no such end.
func (it *InboxItem) ReadyFor(notable bool) (trigger int, ready bool) {
	if it.Agent == nil || it.Agent.AutoAgentNotify == nil || !it.Agent.AutoAgentNotify.AgentStopped {
		return 0, false
	}
	if !notable {
		it.Agent.AutoAgentNotify = nil
		return 0, false
	}
	return it.Agent.AutoAgentNotify.TriggerVersion, true
}

// NameCommand gives an item of the command source the title its command and result make.
func (it *InboxItem) NameCommand(sourceName, fallback string) {
	if it.Source == inboxrun.SourceID {
		it.Title = inboxrun.DisplayTitle(it.Title, it.Connector, it.AccountName, sourceName, fallback)
	}
}

// FinishReview ends the item's outside review with what the reviewer found. concluded says it needs nothing.
func (it *InboxItem) FinishReview(concluded bool, summary, recap, note, sourceName string, rev int) {
	summary, recap, note = strings.TrimSpace(summary), strings.TrimSpace(recap), strings.TrimSpace(note)
	explanation := cmp.Or(summary, recap, note)
	it.Summary = textfmt.Clip(textfmt.OneLine(explanation), 80)
	it.Reason = textfmt.Clip(textfmt.OneLine(cmp.Or(note, explanation)), 300)
	it.Recap = textfmt.Clip(cmp.Or(recap, explanation), recapMax)
	it.TriagedAt, it.TriagedBy, it.TriageRev = it.Last, "model", rev
	if concluded {
		it.Tier, it.Suggestion = TierFYI, nil
	} else {
		it.Tier = TierAction
		it.NameCommand(sourceName, cmp.Or(it.Summary, it.Reason))
	}
	if it.Handling != nil && it.Handling.State == HandlingLooking && it.Handling.SessionID == "" {
		it.Handling = nil
	}
	// Filing a done conclusion already revoked the grant.
	if it.ExternalReview != nil {
		it.InvalidateExternalReview()
	}
}
