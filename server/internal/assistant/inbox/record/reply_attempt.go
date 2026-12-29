package record

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// KeepSuggestionAttempt keeps a among the item's. Resolved display history uses the item's chain bound. An unresolved
// operation keeps at least one proof even after its card is replaced; otherwise cycling through other suggestions
// could permit the same uncertain send.
func (it *InboxItem) KeepSuggestionAttempt(a *InboxSuggestionAttempt) {
	it.SuggestionAttempts = inboxreconcile.KeepBoundedAttempts(it.SuggestionAttempts, a, ChainMax,
		func(v *InboxSuggestionAttempt) bool { return v == nil },
		func(v *InboxSuggestionAttempt) bool {
			return v.Sending() || (it.Suggestion != nil && v.Version == it.Suggestion.Version)
		},
		(*InboxSuggestionAttempt).Unresolved,
		(*InboxSuggestionAttempt).sameOperation)
}

// Unresolved reports whether it may have gone out: it is on its way, or its outcome is not known.
func (a *InboxSuggestionAttempt) Unresolved() bool {
	return a.Status == SuggestionUnknown || a.Status == SuggestionSending
}

// Actual is the reply the attempt sends: its proposal with the text and mentions that were confirmed.
func (a *InboxSuggestionAttempt) Actual() *InboxSuggestion {
	if a == nil || a.Proposal == nil {
		return nil
	}
	actual := *a.Proposal
	actual.Text = a.Text
	if a.MentionsSet || len(a.Mentions) > 0 {
		actual.Mentions = slices.Clone(a.Mentions)
	} else {
		actual.Mentions = outboundtext.ActiveReplyMentions(a.Text, a.Proposal.Mentions)
	}
	return &actual
}

func (a *InboxSuggestionAttempt) sameOperation(c *InboxSuggestionAttempt) bool {
	return a != nil && c != nil && a.ClientID != "" && a.ClientID == c.ClientID && a.Target == c.Target && SameReplySuggestion(a.Actual(), c.Actual(), false)
}

// UncertainReply is the attempt that may already have sent exactly text for g; nil when none may have.
func (it *InboxItem) UncertainReply(g *InboxSuggestion, text string, ignoreDraftingProvenance bool) *InboxSuggestionAttempt {
	if g == nil {
		return nil
	}
	actual := *g
	actual.Text = text
	actual.Mentions = outboundtext.ActiveReplyMentions(text, g.Mentions)
	target := SuggestionReplyTarget(it)
	for _, a := range it.SuggestionAttempts {
		if a != nil && a.Unresolved() && a.Target == target && SameReplySuggestion(a.Actual(), &actual, ignoreDraftingProvenance) {
			return a
		}
	}
	return nil
}

// InheritReplyUncertainty: a newer card is not a new delivery intent for the exact same still-uncertain action. It
// projects that operation's receipt onto g's version, keeping its send identity and outcome time without inventing
// another active sender. Nil when nothing is uncertain.
func (it *InboxItem) InheritReplyUncertainty(g *InboxSuggestion, text string) *InboxSuggestionAttempt {
	proof := it.UncertainReply(g, text, false)
	if proof == nil {
		return nil
	}
	a := SuggestionAttempt(it, g.Version)
	if a == nil {
		a = &InboxSuggestionAttempt{Version: g.Version, Text: text, Mentions: outboundtext.ActiveReplyMentions(text, g.Mentions), MentionsSet: true, ClientID: proof.ClientID, Proposal: CopySuggestion(g), Conversation: g.Conversation, Target: proof.Target}
		it.KeepSuggestionAttempt(a)
	}
	a.Status, a.Retryable, a.Code, a.At, a.RetryAfter = SuggestionUnknown, false, assistantwire.CodeAssistantInDoubt, proof.At, 0
	a.SenderEnded()
	it.HideReplyDraft()
	return a
}

// HideReplyDraft takes a draft stored before suggestions off the item: its reply was confirmed.
func (it *InboxItem) HideReplyDraft() {
	if it.Agent != nil {
		it.Agent.Draft, it.Agent.Note, it.Agent.Changes = "", "", nil
		if it.Agent.State == AgentDrafted {
			it.Agent.State = AgentSkipped
		}
	}
}

// Why an attempt may not go on.
var (
	ErrSuggestionStale    = i18n.ErrEnglish("inbox-errors.suggestion_stale")        // what it confirmed is no longer the item's
	ErrReplyTargetChanged = i18n.ErrEnglish("assistant-inbox.reply_target_changed") // it would reach someone else, or answer something else
)

// AttemptConflict is why a may not go on; nil when nothing changed. It checks proposal identity before its target so a
// replacement still reports a stale version.
func (it *InboxItem) AttemptConflict(a *InboxSuggestionAttempt) error {
	if a.Proposal != nil && a.Proposal.Conversation == nil && a.Proposal.Owner != nil &&
		(it.Agent == nil || it.Agent.MachineID != a.Proposal.Owner.MachineID || it.Agent.SessionID != a.Proposal.Owner.SessionID) {
		return ErrSuggestionStale
	}
	if !it.Open() || SuggestionAttempt(it, a.Version) != a || it.Suggestion == nil || it.Suggestion.Version != a.Version ||
		!SameReplySuggestion(it.Suggestion, a.Proposal, false) {
		return ErrSuggestionStale
	}
	if SuggestionReplyTarget(it) == a.Target {
		return nil
	}
	if it.Mail == nil && it.Suggestion.MailTarget == nil {
		return ErrReplyTargetChanged
	}
	return ErrSuggestionStale
}

// AttemptInForce reports whether a, or a newer version that is an exact receipt of the same confirmed operation, still
// is the item's current reply. Such a receipt is not foreign work, but its own proposal, owner and source must match.
func (it *InboxItem) AttemptInForce(a *InboxSuggestionAttempt) bool {
	return it.AttemptConflict(a) == nil || slices.ContainsFunc(it.SuggestionAttempts, func(c *InboxSuggestionAttempt) bool {
		return c != a && a.sameOperation(c) && it.AttemptConflict(c) == nil
	})
}

// SettleReplyAliases settles only display receipts for a's exact send. They may belong to a newer card, whose
// suggestion and handling effects remain independently fenced. Local rejection of an older version before sending is
// still known-none for a current equivalent card: it may retry the frozen action and ID rather than remain permanently
// uncertain. live says whether the inbox still holds this row.
func (it *InboxItem) SettleReplyAliases(a *InboxSuggestionAttempt, live bool) {
	for _, c := range it.SuggestionAttempts {
		if c == nil || c == a || c.Sending() || !a.sameOperation(c) {
			continue
		}
		c.Status, c.Retryable, c.Code, c.RetryAfter, c.At = a.Status, a.Retryable, a.Code, a.RetryAfter, a.At
		if a.Status == SuggestionFailed && a.Code == "suggestion_stale" && live && it.AttemptConflict(c) == nil {
			c.Code, c.Retryable = assistantwire.CodeInboxSendFailed, true
		}
	}
}

// NewReplyAttempt is the first attempt at sending text for g, named clientID however often it is asked.
func (it *InboxItem) NewReplyAttempt(g *InboxSuggestion, text, clientID string) *InboxSuggestionAttempt {
	a := &InboxSuggestionAttempt{Version: g.Version, Text: text, Mentions: outboundtext.ActiveReplyMentions(text, g.Mentions), MentionsSet: true, ClientID: clientID,
		Proposal: CopySuggestion(g), Conversation: g.Conversation, Target: SuggestionReplyTarget(it)}
	it.KeepSuggestionAttempt(a)
	return a
}

// BindAction freezes the trusted current author and source on a suggestion stored before it kept them, at its first
// confirmation, so it cannot later evade historical guards merely by gaining those fields.
func (it *InboxItem) BindAction(g *InboxSuggestion) {
	if g.Owner == nil {
		if g.Conversation != nil {
			owner := *g.Conversation
			g.Owner = &owner
		} else if it.Agent != nil {
			g.Owner = &assistantwire.SessionRef{MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
		}
	}
	if g.SourceOf == "" {
		g.SourceOf = SuggestionReplyTarget(it)
	}
}

// EditedReply reports whether text, or an instruction, is the user's rather than g's.
func (it *InboxItem) EditedReply(g *InboxSuggestion, a *InboxSuggestionAttempt, text string) bool {
	return text != g.Text || g.ReplyInstruction != "" || it.ReplyInstruction != nil || a != nil && a.Text != "" && a.Text != g.Text
}

// ReplyTransport is the exact text a chosen sender puts out, and its hash.
type ReplyTransport struct {
	hash, send, audit string
	mentions          []connectorwire.OutboundMention
}

func NewReplyTransport(hash, send, audit string, mentions []connectorwire.OutboundMention) *ReplyTransport {
	return &ReplyTransport{hash: hash, send: send, audit: audit, mentions: slices.Clone(mentions)}
}

// Approve binds the attempt to what the owner approved for sender; t is nil when its channel renders the text.
func (a *InboxSuggestionAttempt) Approve(sender proto.SenderKey, t *ReplyTransport) {
	approved, draft, unresolved := a.PayloadSummary(sender)
	if t == nil {
		a.BindApproval(approved, "", draft, unresolved)
		a.ThawTransport()
		return
	}
	a.BindApproval(approved, t.hash, draft, unresolved)
	a.FreezeTransport(t.send, t.audit, t.mentions, visiblewrite.RendererVersionV1)
}

// Authorize records the policy decision the attempt goes out under.
func (a *InboxSuggestionAttempt) Authorize(s *InboxReplyPolicySnapshot) {
	a.Category, a.Route, a.ContentVersion, a.PolicyRevision, a.Reviewed = s.Category, s.Route, s.ContentVersion, s.PolicyRevision, s.Reviewed
}

// Retry is why the attempt may not be tried again; nil when it is known not sent and may.
func (a *InboxSuggestionAttempt) Retry() error {
	switch {
	case a.Status != SuggestionFailed:
		return ErrReplyInDoubt()
	case !a.Retryable:
		return FailedAttemptErr(a.Code, a.RetryAfter)
	}
	return nil
}

// Mention is a person a reply names.
type Mention = connector.InboxMention

// ActiveMentions are the mentions text still names.
func ActiveMentions(text string, mentions []Mention) []Mention {
	return outboundtext.ActiveReplyMentions(text, mentions)
}

// SameReplyAttempt finds the attempt at exactly this text and these moves to the item's present target: one that was
// sent, or one that may have been. An unresolved one is found even after its draft was rejected, replaced, or left the
// policy's scope: a fresh caller UUID is not evidence that the previous external reply is known not to exist.
func (it *InboxItem) SameReplyAttempt(text string, changes []assistantwire.DocChange, sent bool) *InboxSuggestionAttempt {
	text, target := strings.TrimSpace(text), SuggestionReplyTarget(it)
	for _, a := range it.SuggestionAttempts {
		if a == nil || a.Target != target || sent && a.Status != SuggestionSent || !sent && !a.Unresolved() {
			continue
		}
		if actual := a.Actual(); actual == nil {
			if a.Text == text && len(changes) == 0 {
				return a
			}
		} else if actual.Text == text && slices.Equal(actual.Changes, changes) {
			return a
		}
	}
	return nil
}
