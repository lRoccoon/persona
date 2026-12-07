package connectorwire

import (
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Tier is the inbox's tier a connector's rules decide for a thing (InboxThing.Tier).
type Tier string

// Tiers: needs the user, worth knowing, noise.
const (
	TierAction Tier = "action"
	TierFYI    Tier = "fyi"
	TierNoise  Tier = "noise"
)

// Known says whether t is one of the tiers ("" is not: it leaves the tier to the model).
func (t Tier) Known() bool { return t == TierAction || t == TierFYI || t == TierNoise }

// ConnectorCommitOID is an observed Git commit object ID (SHA), not an entity ID. Empty means unknown.
type ConnectorCommitOID string

// Done reasons of an InboxThing (the inbox item's done_by).
const (
	// DoneRead means the thread is over without the user: merged, closed, the request withdrawn.
	DoneRead    = "read"    // over without the user: merged, closed, the request withdrawn
	DoneReplied = "replied" // the user answered (here or elsewhere)
)

// InboxThing is one thread a connector thinks may need the user. The hub turns things into inbox items: one open
// item per thread gathers its later moves until the user deals with it; a move after that starts a new item. What
// happens to an item afterwards (triage, the AI twin, done, kept for a while) is the hub's, the same for every source.
type InboxThing struct {
	ReleaseEntity        *ReleaseEntity `json:"release_entity,omitempty"`
	ReleaseLegacyThreads []string       `json:"release_legacy_threads,omitempty"`
	// Thread is the connector's stable key of the thread ("example-org/example-repo#12").
	Thread string `json:"thread"`
	// Kind is the connector's kind of thing ("review_requested"): prompts/inbox/kinds/<id>.md tells the models
	// what it means; Label is the row's tag for people ("review requested").
	Kind         string        `json:"kind"`
	Label        string        `json:"label,omitempty"`
	Title        string        `json:"title,omitempty"`
	Sender       string        `json:"sender,omitempty"` // who made the newest move
	PreviewMedia []ThreadMedia `json:"preview_media,omitempty"`
	Preview      string        `json:"preview,omitempty"` // the newest move in a line
	Context      string        `json:"context,omitempty"` // the thread as text, for triage, drafting and the AI twin
	// At is when the newest move happened; Last marks it, and a different Last adds to the open item.
	At   time.Time `json:"at,omitempty"`
	Last string    `json:"last,omitempty"`
	URL  string    `json:"url,omitempty"` // the thread on the web, opened in the app
	// ThreadState is the observed lifecycle of a GitHub pull request: open, closed or merged.
	ThreadState string `json:"thread_state,omitempty"`
	// HeadOID is the pull request's current head when the source already read its details. It lets an associated
	// criterion evidence observation reuse that response instead of making another provider request.
	HeadOID ConnectorCommitOID `json:"head_oid,omitempty"`
	// OpenURL is a link the system opens instead (sms:…: "Reply in Messages"), kept apart from URL.
	OpenURL string `json:"open_url,omitempty"`
	// ReplyTo says where a reply goes and who sees it ("Comment on example-org/example-repo#12 (anyone who can see the repo)");
	// CanReply: Reply works for this thread.
	ReplyTo  string `json:"reply_to,omitempty"`
	CanReply bool   `json:"can_reply,omitempty"`
	// Avatar is the thread's picture (docs/protocol/protocol.md "Avatars"): one of the connector's own media refs
	// (Threads.Media; the ref its ThreadChat.Avatar has) or an https address the hub fetches, either always naming the
	// same bytes. The other person of a private chat, a group's own; the Inbox row draws it, the initial without one.
	// At most 2048 bytes (extwire.AvatarValueMost); a longer one, or an http:// address, is none.
	Avatar string `json:"avatar,omitempty"`
	// Tier is the tier the connector's rules decide (action, fyi, noise): the item gets it without a model. "" leaves it
	// to the model (a human's ordinary comment). Why says which rule, for people ("Rule: a human @-mentions you").
	Tier Tier   `json:"tier,omitempty"`
	Why  string `json:"why,omitempty"`
	// OwnerAssigned means the selected card explicitly names the current user
	// in a responsibility role. The built-in Lark source uses it to override
	// sender mutes only; chat mutes and already handled state still apply.
	OwnerAssigned bool `json:"owner_assigned,omitempty"`
	// Rules are the user's own triage rules for this thing, in their words (a source's or an account's): when set
	// the model gets them instead of the hub's inbox.rules; the default criteria stay underneath. "" uses inbox.rules.
	Rules string `json:"rules,omitempty"`
	// Done ends the open item (DoneRead, DoneReplied): the thread is over; Why says how when it is not obvious
	// ("GitHub: succeeded later").
	Done string `json:"done,omitempty"`
	// Read: seen somewhere else (the notification read on GitHub); an item that does not need the user is done.
	Read bool `json:"read,omitempty"`
	// Tags are what the thing is about, for muting and rules: its repository, chat, sender (TagRepo, TagChat,
	// TagSender: the row's menu offers to mute those), a CI failure's branch. The hub mutes by them for every source.
	Tags []Tag `json:"tags,omitempty"`
	// Extra is what an item the hub used to make itself had besides the generic fields (ThingExtra): only a connector
	// taking over one of the hub's own (MigratableConnectors) sends it, and only for it does the hub read it.
	Extra *ThingExtra `json:"extra,omitempty"`
	// Group makes the thing a batch of a conversation's new messages to relate to its events (a connector that
	// declares CapGroup, docs/assistant/inbox.md "Event grouping"): the hub never makes it an item. Thread, Context (the new messages'
	// text), Rules and Last go with it.
	Group *ThingGroup `json:"group,omitempty"`
	// ID and Meta are an event's (Grouper.GroupAppend's answer): the item's id, and what the connector keeps about the
	// event (its messages…), stored and handed back as it is: the hub never reads it.
	ID   string          `json:"id,omitempty"`
	Meta json.RawMessage `json:"meta,omitempty"`
	// Parent is what the thing grew out of, when the connector knows (a reply to a todo's card, a thread an agent
	// opened): the item keeps it, unless the user set another. Optional; the hub only keeps and lists it.
	Parent *ThingParent `json:"parent,omitempty"`
	// OwnerPromise is an observation from the built-in Lark CLI pilot. The
	// assistant consumes it before admitting an ordinary Inbox item.
	OwnerPromise *OwnerPromise `json:"owner_promise,omitempty"`
	// OwnerResponse is what the user did in the source after the thread's newest incoming messages, reported as
	// evidence: the hub decides whether it settles the item (docs/assistant/inbox.md "Handled elsewhere"). Optional;
	// a hub that does not know it behaves as before.
	OwnerResponse *OwnerResponse `json:"owner_response,omitempty"`
	// Channel is the conversation of the connector the thing came from (a chat, a mailbox, a webhook), when one
	// connector fronts several: the item keeps and lists it, so the apps can group by it and an Inbox scope can name
	// it (docs/assistant/inbox.md "Channels and scopes"). Optional; one that does not hold (ThingChannel.Usable) is none.
	Channel *ThingChannel `json:"channel,omitempty"`
}

// OwnerResponseKind is what the user did in the source (OwnerResponse.Kind): a closed set. A kind this hub does not
// know is not evidence (Known).
type OwnerResponseKind string

// Kinds of an OwnerResponse.
const (
	OwnerResponseReply    OwnerResponseKind = "reply"    // the user wrote the thread's newest messages (with Done: DoneReplied)
	OwnerResponseReaction OwnerResponseKind = "reaction" // the user has a reaction on one of the unanswered incoming messages (no Done)
)

// Known says whether k is one of the kinds.
func (k OwnerResponseKind) Known() bool { return k == OwnerResponseReply || k == OwnerResponseReaction }

// OwnerResponse is the user's own response in the source, as a connector saw it. Kind is OwnerResponseReply or
// OwnerResponseReaction. Text is a reply's words (the connector may cut them), Reaction the source's key of a reaction
// ("OK", "THUMBSUP"). On is the message replied or reacted to, when known. Position is the evidence's stable key in the
// connector's own words (a message position, "reaction:<message>:<key>"): the same response always has the same one.
type OwnerResponse struct {
	Kind     OwnerResponseKind `json:"kind"`
	Text     string            `json:"text,omitempty"`
	Reaction string            `json:"reaction,omitempty"`
	On       string            `json:"on,omitempty"`
	At       time.Time         `json:"at,omitzero"`
	Position string            `json:"position"`
}

// ThingChannel is the conversation a thing came from within its connector: ID is stable for it (the connector's own,
// compared only with the same connector's), Kind what it is and Name what people read.
type ThingChannel struct {
	ID   ThingChannelID   `json:"id"`
	Kind ThingChannelKind `json:"kind"`
	Name string           `json:"name,omitempty"`
}

// ThingChannelID is a connector's own id of one of its conversations: stable for it, compared only with ids of the
// same connector.
type ThingChannelID string

// ThingChannelKind is what a channel is, a closed set. A kind the hub does not know is kept as ChannelOther.
type ThingChannelKind string

// The kinds of a channel.
const (
	ChannelDirect   ThingChannelKind = "direct"
	ChannelGroup    ThingChannelKind = "group"
	ChannelTopic    ThingChannelKind = "topic"
	ChannelMail     ThingChannelKind = "mail"
	ChannelWebhook  ThingChannelKind = "webhook"
	ChannelSchedule ThingChannelKind = "schedule"
	ChannelRepo     ThingChannelKind = "repo"
	ChannelDoc      ThingChannelKind = "doc"
	ChannelOther    ThingChannelKind = "other"
)

// Known says whether k is one of the kinds.
func (k ThingChannelKind) Known() bool {
	switch k {
	case ChannelDirect, ChannelGroup, ChannelTopic, ChannelMail, ChannelWebhook, ChannelSchedule, ChannelRepo, ChannelDoc, ChannelOther:
		return true
	}
	return false
}

// The most a channel's id (bytes) and name (runes) may be.
const (
	ChannelIDMost   = 128
	ChannelNameMost = 80
)

// Usable gives the channel as the hub keeps it (its name trimmed, a kind it does not know as ChannelOther), and
// whether it holds: an id of 1 to ChannelIDMost bytes without control characters and a name of at most
// ChannelNameMost characters without control characters.
func (c *ThingChannel) Usable() (ThingChannel, bool) {
	if c == nil || c.ID == "" || len(c.ID) > ChannelIDMost || hasControl(string(c.ID)) {
		return ThingChannel{}, false
	}
	name := strings.TrimSpace(c.Name)
	if utf8.RuneCountInString(name) > ChannelNameMost || hasControl(name) {
		return ThingChannel{}, false
	}
	kind := c.Kind
	if !kind.Known() {
		kind = ChannelOther
	}
	return ThingChannel{ID: c.ID, Kind: kind, Name: name}, true
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

// OwnerPromise carries the exact source of a hand-typed follow-up. Request
// identifies the preceding request when the connector could verify it.
type OwnerPromise struct {
	ChatID    LarkChatID    `json:"chat_id"`
	TopicID   LarkTopicID   `json:"topic_id"`
	RequestID LarkMessageID `json:"request_id,omitempty"`
	Model     bool          `json:"model,omitempty"`
}

type LarkTopicID string

// LarkMessageID identifies a Lark message on the wire.
type LarkMessageID string

// String returns the Lark message ID as it is on the wire.
func (id LarkMessageID) String() string { return string(id) }

// OwnerPromiseKind identifies the pilot's private Inbox reminder.
const OwnerPromiseKind = "owner_promise"

// ThingParent is a thing's parent: kind "inbox" (an item's id), "todo" (a todo's id), "session" (a coding Agent's
// "<machine>/<session>") or "agent" (a personal Agent's "<source>:<sessionKey>").
type ThingParent struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ThingGroup is a batch to relate: its id (the same each time the same batch is handed again) and the new messages'
// ids, opaque to the hub.
type ThingGroup struct {
	Batch string   `json:"batch"`
	New   []string `json:"new"`
}

// The connector's tools for relating (GroupToolCall.Name): the messages before one, around one, and a search.
const (
	GroupMessagesBefore = "messages_before"
	GroupMessagesAround = "messages_around"
	GroupSearch         = "search"
)

// GroupToolCall is one of the connector's tools called for the model, in a conversation; Args as the model wrote them.
type GroupToolCall struct {
	Thread string          `json:"thread"`
	Name   string          `json:"name"`
	Args   json.RawMessage `json:"args,omitempty"`
}

// GroupAppend adds messages to one event: an existing one (Event, with its Meta) or a new one (Event "", Meta null),
// which may continue a done one. The answer is the event as a thing, with its ID and Meta.
type GroupAppend struct {
	Thread    string          `json:"thread"`
	Event     string          `json:"event"`
	Meta      json.RawMessage `json:"meta"`
	Messages  []string        `json:"messages"`
	Continues string          `json:"continues,omitempty"`
}

// GroupEvent is an event as the connector's fallback reads it.
type GroupEvent struct {
	ID   string          `json:"id"`
	Meta json.RawMessage `json:"meta"`
	Done bool            `json:"done"`
}

// GroupFallback asks the connector to group a batch by structure (replies and quotes, topics, one sender's run,
// gaps in time), with the conversation's events.
type GroupFallback struct {
	Thread string       `json:"thread"`
	Batch  string       `json:"batch"`
	Events []GroupEvent `json:"events"`
}

// GroupFallbackResult puts each new message in an existing event (Assign) or a new one (New, by its own key, with its
// rule tier and a title).
type GroupFallbackResult struct {
	Assign []GroupAssign `json:"assign"`
	New    []GroupNew    `json:"new"`
}

type GroupAssign struct {
	Message string `json:"message"`
	Event   string `json:"event"`
}

type GroupNew struct {
	Key      string   `json:"key"`
	Messages []string `json:"messages"`
	RuleTier Tier     `json:"rule_tier,omitempty"`
	Title    string   `json:"title,omitempty"`
}

// MigratableConnectors are the hub's own connectors a plugin may take over while they move out of the hub (Feishu
// through the Lark extension, docs/plans/plan-extensions.md "Step 3"; GitHub, #2830): a plugin's connector with the same id replaces
// the hub's while the plugin is on, and its inbox things may carry the items' own blocks (ThingExtra).
var MigratableConnectors = []string{"lark", "github"}

// ThingExtra is an inbox item's own fields that the generic thing has no place for: the item keeps the shape the
// apps know (the Feishu item's lark / doc / moment block, its avatar and count) instead of the generic connector block.
type ThingExtra struct {
	Source      string    `json:"source,omitempty"`
	Account     string    `json:"account,omitempty"`
	AccountName string    `json:"account_name,omitempty"`
	LegacyID    string    `json:"legacy_id,omitempty"` // the id the hub would have given the item itself
	Avatar      string    `json:"avatar,omitempty"`
	Count       int       `json:"count,omitempty"`
	StartedAt   time.Time `json:"started_at,omitempty"`
	RuleTier    string    `json:"rule_tier,omitempty"`
	// The item's block, as the hub's own item had it (one of them).
	Lark   json.RawMessage `json:"lark,omitempty"`
	Doc    json.RawMessage `json:"doc,omitempty"`
	Moment json.RawMessage `json:"moment,omitempty"`
}

// HasBlock says whether the extra carries one of the items' own blocks (lark, doc, moment): only those keep the
// shape the hub's own items had. Extra with a rule tier alone (a connector taking over GitHub) is a generic item's.
func (e *ThingExtra) HasBlock() bool {
	return e != nil && (len(e.Lark) > 0 || len(e.Doc) > 0 || len(e.Moment) > 0)
}

// Tag is one thing an inbox thing is about: Key (TagRepo…), the Value it matches by (an id), the Name people read.
type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Name  string `json:"name,omitempty"`
}

// Tag keys. The user can mute by the first three (the inbox row's "Mute this repository" / "chat" / "sender").
const (
	TagRepo   = "repo"
	TagChat   = "chat"
	TagSender = "sender"
	TagBranch = "branch"
	// TagExternalObject is a canonical source object URL when the row opens a related view instead.
	TagExternalObject = "external_object"
)

// MentionUserID is a person's user ID on the connector's own service, as verified for a real @ mention.
type MentionUserID string

// InboxMention binds an exact @name in InboxReply.Text to a verified external user ID.
type InboxMention struct {
	ID   MentionUserID `json:"id"`
	Name string        `json:"name"`
}

// InboxReply is a reply to one of a connector's inbox items.
type InboxReply struct {
	Thread string `json:"thread"`
	ItemID string `json:"item_id,omitempty"` // the hub's inbox item
	Last   string `json:"last,omitempty"`    // the newest move the item holds (InboxThing.Last): what the reply answers
	Text   string `json:"text,omitempty"`
	// Mentions lists explicit @name bindings (verified user ID + exact display name) for connectors that support real @ mentions.
	Mentions []InboxMention `json:"mentions,omitempty"`
	// ClientID is the app's id for the send: a retry with the same one goes out once (empty: the connector derives one).
	ClientID string `json:"client_id,omitempty"`
	// Changes move a document row's status first (a document item's "Change status", the AI twin's proposal); Text may then be empty.
	Changes []StatusChange `json:"changes,omitempty"`
}

// StatusChange moves one row's status column to a value it offers (the hub's DocChange).
type StatusChange struct {
	Ref   string `json:"ref"`
	Field string `json:"field"`
	Value string `json:"value"`
}
