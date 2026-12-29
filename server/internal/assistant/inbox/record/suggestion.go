package record

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

const (
	SuggestionSending = "sending"
	SuggestionUnknown = "unknown"
	SuggestionFailed  = "failed"
	SuggestionSent    = "sent"
)

type InboxReplyApproval struct {
	Version        int    `json:"version"`
	Notified       bool   `json:"notified,omitempty"`
	PreviousUrgent bool   `json:"previous_urgent,omitempty"`
	PreviousReason string `json:"previous_reason,omitempty"`
	Explanation    string `json:"explanation"`
	NoteSuffix     string `json:"note_suffix,omitempty"`
	LegacyNote     bool   `json:"legacy_note,omitempty"`
	ChainID        string `json:"chain_id,omitempty"`
}

// LegacySuggestion is an AI twin draft stored before suggestions, as a reply suggestion (version 1); nil for none.
func LegacySuggestion(it *InboxItem) *InboxSuggestion {
	a := it.Agent
	if it.Suggestion != nil || it.Handling != nil || a == nil || a.State != AgentDrafted || strings.TrimSpace(a.Draft) == "" {
		return nil
	}
	at := it.UpdatedAt.UTC()
	if a.DraftedAt != nil {
		at = a.DraftedAt.UTC()
	}
	return &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: a.Draft, Note: a.Note, Changes: a.Changes, At: at}
}

// CurrentSuggestion is the item's suggestion as listed (an old draft's too).
func CurrentSuggestion(it *InboxItem) *InboxSuggestion {
	if it.Suggestion != nil {
		return it.Suggestion
	}
	return LegacySuggestion(it)
}

// InboxSuggestionAttempt retains a confirmed reply's result independently of the current suggestion. The first
// client ID and payload are authoritative for that version; listed copies omit those internal send bindings.
type InboxSuggestionAttempt struct {
	Version               int                          `json:"version"`
	Status                string                       `json:"status"`
	Retryable             bool                         `json:"retryable"`
	Code                  string                       `json:"code,omitempty"`
	Text                  string                       `json:"text"`
	Mentions              []connectorwire.InboxMention `json:"mentions,omitempty"`
	MentionsSet           bool                         `json:"mentions_set,omitempty"`
	At                    time.Time                    `json:"at"` // latest reservation or outcome, not the replacement suggestion's time
	Conversation          *assistantwire.SessionRef    `json:"conversation,omitempty"`
	RetryAfter            int                          `json:"retry_after,omitempty"`
	ClientID              string                       `json:"client_id,omitempty"`
	Proposal              *InboxSuggestion             `json:"proposal,omitempty"`
	Target                string                       `json:"target,omitempty"`
	Category              string                       `json:"category,omitempty"`
	Route                 string                       `json:"route,omitempty"`
	ContentVersion        string                       `json:"content_version,omitempty"`
	PolicyRevision        string                       `json:"policy_revision,omitempty"`
	Reviewed              bool                         `json:"reviewed,omitempty"`
	active                bool
	approvedPayloadHash   string
	approvedTransportHash string
	draftPayloadHash      string
	unresolvedEntityCount int
	frozenSendText        string
	frozenAuditText       string
	frozenWireMentions    []connectorwire.OutboundMention
	frozenRendererVersion string
	hasFrozenTransport    bool
}

func ListedSuggestionAttempts(attempts []*InboxSuggestionAttempt) []*InboxSuggestionAttempt {
	if len(attempts) == 0 {
		return nil
	}
	out := make([]*InboxSuggestionAttempt, 0, len(attempts))
	for _, a := range attempts {
		if a == nil {
			continue
		}
		c := *a
		c.Mentions = slices.Clone(a.Mentions)
		c.MentionsSet = false
		c.ClientID, c.Target, c.Proposal, c.active = "", "", nil, false
		c.approvedPayloadHash, c.approvedTransportHash, c.draftPayloadHash, c.unresolvedEntityCount = "", "", "", 0
		c.frozenSendText, c.frozenAuditText, c.frozenWireMentions, c.frozenRendererVersion, c.hasFrozenTransport = "", "", nil, "", false
		c.Category, c.Route, c.ContentVersion, c.PolicyRevision = "", "", "", ""
		c.Reviewed = false
		if c.Status == SuggestionSending && !a.active {
			c.Status, c.Retryable = SuggestionUnknown, false
		}
		if c.Conversation != nil {
			ref := *c.Conversation
			c.Conversation = &ref
		}
		out = append(out, &c)
	}
	return out
}

func SuggestionAttempt(it *InboxItem, version int) *InboxSuggestionAttempt {
	for _, a := range it.SuggestionAttempts {
		if a != nil && a.Version == version {
			return a
		}
	}
	return nil
}

// A reply's recipient and source position must not change while a confirmation is saved or sent. This does not
// depend on title/triage/read state, which may change without changing what the reply answers.
func SuggestionReplyTarget(it *InboxItem) string {
	thread, replyTo, threadKind, canReply := MigratedThread(it), "", "", false
	if it.Lark != nil {
		replyTo, threadKind = it.Lark.ReplyTo, it.Lark.ThreadKind
	}
	if it.Connector != nil {
		thread, replyTo, canReply = it.Connector.Thread, it.Connector.ReplyTo, it.Connector.CanReply
	}
	var doc *assistantwire.DocReply
	var docURL, docLink, docType string
	if it.Doc != nil {
		docURL, docLink, docType = it.Doc.URL, it.Doc.Link, it.Doc.Type
		if it.Doc.Reply != nil {
			r := *it.Doc.Reply
			r.Label = ""
			doc = &r
		}
	}
	if it.Moment != nil {
		replyTo = it.Moment.ReplyTo
	}
	return inboxreconcile.ComputeReplyTargetHash(it.Source, it.Account, it.Kind, it.Last, thread, replyTo, threadKind, canReply, MailTargetOf(it.Mail), doc, docURL, docLink, docType)
}

func ReplySuggestionTargetChanged(it *InboxItem, g *InboxSuggestion) bool {
	return g.Kind == SuggestReply && g.SourceOf != "" && g.SourceOf != SuggestionReplyTarget(it)
}

// AnswerOnlyMay reports whether an answer-only device (the watch) may confirm g with text: only a reply or a conclusion,
// as text that asks no Agent. known is false when the words that ask one could not be read.
func AnswerOnlyMay(g *InboxSuggestion, text string, known bool, prefixes []string) bool {
	return g != nil && g.Kind != SuggestAgent && g.Kind != SuggestTodo && g.Kind != SuggestHandoff && !g.Handback && len(g.Changes) == 0 &&
		known && !assistantwire.AsksAgentWith(text, prefixes)
}

// ExactTarget reports whether the item stands for one exact message and it is the one a client expects; uid and version
// are nil when the client does not say.
func (it *InboxItem) ExactTarget(uid *uint32, version *string) bool {
	t := MailTargetOf(it.Mail)
	return t != nil && (uid == nil || *uid == t.UID) && (version == nil || *version == t.Version)
}
