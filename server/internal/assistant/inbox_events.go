package assistant

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Inbox events, phase 1 (docs/assistant/inbox.md "Events and handling chain"): an item is an event. Besides what it always had it
// keeps its handling chain (chain: the key calls in time order, recorded by the program where they happen; the sole exception is
// reported, a processing conversation's unverified statement that it or an Agent did something, drawn as "assistant says"), whether
// it is urgent, the manager's recap, the processing conversation bound to it (handling),
// at most one suggestion, and the items it is related to across atoms. Its section (status) is computed from those.

// Item statuses (InboxItem.Status, listed for open items only).
const (
	StatusAction  = "action"  // "Needs you"
	StatusWorking = "working" // "In progress"
	StatusFYI     = "fyi"     // "FYI"
	StatusNoise   = "noise"   // "Folded"
)

// Chain entry kinds (InboxChainEntry.Kind).
const (
	ChainReceived    = "received"
	ChainMerged      = "merged" // rows merged by hand, or split again (inbox_merge.go)
	ChainTriaged     = "triaged"
	ChainHandling    = "handling"
	ChainSent        = "sent"
	ChainAgent       = "agent"
	ChainConfirmed   = "confirmed"
	ChainRejected    = "rejected"
	ChainInstructed  = "instructed"
	ChainSelfReplied = "self_replied"
	ChainFailed      = "failed"
	ChainConcluded   = "concluded"
	ChainDone        = "done" // filed (by the user, read elsewhere, the manager): not in the contract's table, drawn generically
	// Following up (docs/assistant/inbox.md "Following up"): drawn from text with a generic icon by apps from before.
	ChainReopened     = "reopened"      // new messages reopened a handled event
	ChainWaiting      = "waiting"       // the processing conversation waits on the other side, until a time to look again
	ChainCheck        = "check"         // it was looked at again when that time came
	ChainAgentStopped = "agent_stopped" // an Agent started for it stopped, with its last words
	ChainReported     = "reported"      // a step the assistant or an Agent says it took, which the program did not see
)

// Where a chain entry's step happened (InboxChainEntry.Via): a source's id (the item's Source, or another source's),
// or one of these. Absent on entries from before: the apps go by the kind.
const (
	ViaAgent     = "agent"     // an Agent session
	ViaAssistant = "assistant" // the manager or its processing conversation
	ViaUser      = "user"      // the user, in Persona
)

// DoneByMuted is a done chain entry's By value for filing by a mute. It is not a done_by value: muted items keep done_by "read".
const DoneByMuted = "muted"

const (
	chainMax         = 50  // entries kept, the newest
	chainMessagesMax = 10  // messages a received entry carries
	chainMessageText = 200 // characters of one
	recapMax         = 600
)

// Link types of a chain entry.
const (
	LinkSource  = "source"
	LinkSession = "session"
	LinkItem    = "item"
	LinkTodo    = "todo" // a to-do the row was turned into (inbox_todo.go, #6480)
)

// InboxChainEntry is one key call on an event.
type InboxChainEntry struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
	// TurnAt is the node's session activity time (the transcript's last activity), written only on agent_stopped.
	// At stays hub-side and nondecreasing for display; the once-per-stop check compares only TurnAt with the node's time.
	TurnAt   *time.Time          `json:"turn_at,omitempty"`
	Kind     string              `json:"kind"`
	Text     string              `json:"text"`
	Edited   bool                `json:"edited,omitempty"`
	Detail   string              `json:"detail,omitempty"`
	Count    int                 `json:"count,omitempty"`
	Sender   string              `json:"sender,omitempty"`
	Messages []InboxChainMessage `json:"messages,omitempty"`
	Link     *InboxChainLink     `json:"link,omitempty"`
	Via      string              `json:"via,omitempty"`
	// By is how a done entry filed the item, as a value rather than words: a done_by, or "muted" (filed by a mute,
	// whose done_by is read). The state key tells done_muted from done_read by it.
	By string `json:"by,omitempty"`
}

// InboxChainMessage is one message of a received batch.
type InboxChainMessage = assistantwire.InboxChainMessage

// InboxChainLink is where tapping an entry goes.
type InboxChainLink struct {
	Type      string `json:"type"`
	Position  string `json:"position,omitempty"`
	UID       uint32 `json:"uid,omitempty"`
	URL       string `json:"url,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	ID        string `json:"id,omitempty"`
}

// InboxRelated is another item related to this one across atoms (another chat, another source): listed so the apps
// jump to it; each goes its own way.
type InboxRelated struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

// chainAdd appends an entry stamped with the next id, keeping the newest chainMax. An item from before chains (none
// yet, but messages and a tier) gets its two synthesized entries first, so they don't vanish. The item changed, so
// GET /api/v1/inbox encodes it again (inbox_list_memo.go): many changes put an entry here and make a call before they
// save, or never save (a reply kept open). Under b.mu.
func (b *inboxBook) chainAdd(it *InboxItem, e InboxChainEntry) {
	b.listMemo.forget(it.ID)
	if len(it.Chain) == 0 && e.Kind != ChainReceived {
		it.Chain = synthesizedChain(b.userLang(), it)
		it.ChainSeq = len(it.Chain)
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	it.ChainSeq++
	e.ID = "c" + strconv.Itoa(it.ChainSeq)
	it.Chain = append(it.Chain, e)
	it.Chain = inboxcontext.TrimChain(it.Chain, chainMax, func(e InboxChainEntry) string { return e.Kind }, ChainConfirmed, ChainRejected, ChainInstructed)
}

// synthesizedChain is what an item from before chains shows: received and triaged, from its fields.
func synthesizedChain(l i18n.Lang, it *InboxItem) []InboxChainEntry {
	if it.Count == 0 && it.Last == "" {
		return nil
	}
	recv := InboxChainEntry{ID: "c1", At: it.StartedAt.UTC(), Kind: ChainReceived, Count: max(it.Count, 1), Sender: it.Sender,
		Link: firstLink(it), Via: it.Source}
	recv.Text = receivedText(l, it, recv.Count, recv.Sender)
	out := []InboxChainEntry{recv}
	if it.Tier != "" {
		at := it.UpdatedAt.UTC()
		if at.Before(recv.At) {
			at = recv.At
		}
		t := triagedEntry(l, it)
		t.ID, t.At = "c2", at
		out = append(out, t)
	}
	return out
}

// Entries predating Via can still carry a mail UID or a chat position.
func (it *InboxItem) receivedMail(e *InboxChainEntry) bool {
	if e.Via != "" {
		return e.Via == "mail"
	}
	if l := e.Link; l != nil && l.Type == LinkSource && (l.UID != 0 || l.Position != "" || l.URL != "") {
		return l.UID != 0
	}
	return it.Mail != nil || it.Source == "mail"
}

// listedChain is the chain as listed: an item from before chains gets its synthesized entries (loadInbox gives
// them in the user's language; one made since always has a received entry). A conclusion has no link (it expands
// inline): one stored with the conversation's link before is listed without it.
func listedChain(it *InboxItem) []InboxChainEntry {
	if len(it.Chain) == 0 {
		return synthesizedChain(i18n.Default, it)
	}
	return inboxcontext.CloneSanitizedChain(it.Chain, func(e *InboxChainEntry) {
		e.TurnAt = nil // node-side dedup bookkeeping, never sent to the apps
		if e.Kind == ChainReceived && it.receivedMail(e) {
			e.Messages = inboxview.CleanMailMessages(e.Messages)
		}
		if e.Kind == ChainConcluded {
			e.Link = nil
		}
	})
}

func triagedEntry(l i18n.Lang, it *InboxItem) InboxChainEntry {
	text, detail := inboxcontext.TriagedEntryCopy(l, inboxautoagent.TriagedChainKey(it.Tier, it.Urgent, it.ResponseTier), it.Tier, it.Reason)
	return InboxChainEntry{Kind: ChainTriaged, Text: text, Detail: detail, Via: ViaAssistant}
}

// noteTriaged records that the item was sorted at its current content. A re-triage that lands on the same tier (and
// urgency) adds nothing: the chain holds key calls, not every pass. Under b.mu.
func (b *inboxBook) noteTriaged(it *InboxItem) {
	e := triagedEntry(b.userLang(), it)
	if inboxcontext.NeedsTriagedEntry(it.Chain, ChainTriaged, e.Text, func(c InboxChainEntry) string { return c.Kind }, func(c InboxChainEntry) string { return c.Text }) {
		b.chainAdd(it, e)
	}
}

func receivedText(l i18n.Lang, it *InboxItem, count int, sender string) string {
	return inboxcontext.ReceivedText(l, it.Mail != nil, count, sender)
}

// firstLink is where the item's first message is in its source.
func firstLink(it *InboxItem) *InboxChainLink {
	switch {
	case it.Lark != nil && it.Lark.StartPosition != "":
		return &InboxChainLink{Type: LinkSource, Position: it.Lark.StartPosition}
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		return &InboxChainLink{Type: LinkSource, UID: it.Mail.UIDs[0]}
	}
	return sourceLink(it)
}

// sourceLink is the item's own source page, at its URL when it has one.
func sourceLink(it *InboxItem) *InboxChainLink {
	var connURL, docURL string
	if it.Connector != nil {
		connURL = it.Connector.URL
	}
	if it.Doc != nil {
		docURL = it.Doc.URL
	}
	return &InboxChainLink{Type: LinkSource, URL: inboxcontext.SourceLinkURL(connURL, docURL)}
}

// inboxSeen is what an item held before a collection moved it: received entries say what came in since.
type inboxSeen struct {
	last  string
	count int
	uids  []uint32
}

func seenOf(it *InboxItem) inboxSeen {
	s := inboxSeen{last: it.Last, count: it.Count}
	if it.Mail != nil {
		s.uids = slices.Clone(it.Mail.UIDs)
	}
	return s
}

// noteReceived records the batch that just came into the item (its Last moved from prev's). A batch immediately after
// another received batch merges into that entry: its count and messages join the earlier ones, its time becomes the
// entry's, and the entry keeps the first batch's id and link. messages, when the caller has them (mail), are the
// batch's; else they are read from the item. Under b.mu.
func (b *inboxBook) noteReceived(it *InboxItem, prev inboxSeen, messages []InboxChainMessage, sourceEvent ...string) {
	// Only this message's event (captureExternalInbox, below) carries the full text; later ones match on the preview.
	defer func() { it.lastText, it.lastTextOf, it.lastMentioned = "", "", false }()
	if it.Last == prev.last && prev.last != "" {
		return
	}
	// followMerged consumes this per-round fact before the next collection. Unlike a timestamp comparison with the
	// survivor, it proves that this member itself advanced even when its source event is older than the survivor's.
	it.invalidateExternalReview()
	it.receivedInCollection = true
	b.captureExternalInbox(it, sourceEvent)
	fresh := prev.last == "" && len(it.Chain) == 0
	n := max(it.Count-prev.count, 1)
	if fresh {
		n = max(it.Count, 1)
	}
	var lastAt time.Time
	if len(it.Chain) > 0 {
		lastAt = it.Chain[len(it.Chain)-1].At
	}
	e := InboxChainEntry{Kind: ChainReceived, Count: n, Sender: it.Sender, At: inboxcontext.ClampReceivedAt(it.UpdatedAt, time.Now(), lastAt), Via: it.Source}
	e.Text = receivedText(b.userLang(), it, n, e.Sender)
	switch {
	case it.Lark != nil:
		e.Link = &InboxChainLink{Type: LinkSource, Position: batchStart(it, prev, n, fresh)}
	case it.Mail != nil:
		e.Link = &InboxChainLink{Type: LinkSource, UID: inboxcontext.FirstNewMailUID(it.Mail.UIDs, prev.uids)}
	default:
		e.Link = sourceLink(it)
	}
	if messages == nil {
		messages = contextMessages(it.Context, n)
	}
	if len(messages) == 0 && strings.TrimSpace(it.Preview) != "" && n == 1 {
		messages = []InboxChainMessage{{Sender: it.Sender, Text: clip(oneLine(it.Preview), chainMessageText)}}
	}
	e.Messages = inboxcontext.TailSlice(messages, chainMessagesMax)
	if len(it.Chain) > 0 && it.Chain[len(it.Chain)-1].Kind == ChainReceived {
		last := &it.Chain[len(it.Chain)-1]
		b.listMemo.forget(it.ID)
		last.Count += e.Count
		last.At, last.Via = e.At, e.Via
		if last.Sender != e.Sender {
			last.Sender = ""
		}
		last.Text = receivedText(b.userLang(), it, last.Count, last.Sender)
		last.Messages = inboxcontext.TailSlice(append(slices.Clone(last.Messages), e.Messages...), chainMessagesMax)
		return
	}
	b.chainAdd(it, e)
}

func batchStart(it *InboxItem, prev inboxSeen, n int, fresh bool) string {
	return inboxview.LarkBatchStart(it.Lark.StartPosition, it.Last, prev.last, n, fresh)
}

func contextMessages(context string, n int) []InboxChainMessage {
	return inboxcontext.MapSlice(inboxview.ParseContextMessages(context, n, chainMessageText), func(p [2]string) InboxChainMessage {
		return InboxChainMessage{Sender: p[0], Text: p[1]}
	})
}

// file files an item (done_by by) and records it on the chain. Under b.mu.
func (b *inboxBook) file(it *InboxItem, at time.Time, by string) {
	it.done(at, by)
	if key := inboxcontext.DoneChainKey(by, doneByManager, NowDoneAgedOut, NowDoneSuperseded); key != "" {
		b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: at.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain."+key), By: by})
	}
}

// doneByManager is done_by for an item the manager concluded needs nothing.
const doneByManager = "manager"

// hasChainEventAt checks which event produced a recorded timestamp.
func (it *InboxItem) hasChainEventAt(kind string, at time.Time) bool {
	return slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == kind && e.At.Equal(at)
	})
}

// noteSelfReplied records that the user answered in the source itself, not through Persona. Under b.mu.
func (b *inboxBook) noteSelfReplied(it *InboxItem, at time.Time) {
	b.chainAdd(it, InboxChainEntry{Kind: ChainSelfReplied, At: at.UTC(),
		Text: i18n.T(b.userLang(), "assistant-inbox_chain.self_replied", i18n.Args{"source": b.sourceName(it.Source)}), Link: &InboxChainLink{Type: LinkSource}})
}

// noteSent records a message Persona sent for the item. Under b.mu.
func (b *inboxBook) noteSent(it *InboxItem, at time.Time) {
	key := inboxcontext.SentChainKey(it.Lark != nil, it.Mail != nil, it.Doc != nil || it.Moment != nil || it.Connector != nil)
	b.chainAdd(it, InboxChainEntry{Kind: ChainSent, At: at.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain."+key), Link: sentLink(it)})
	it.HandedDrafts, it.HandedCards = nil, nil // a draft handed the composer is the next send's at most, never a later one's (#28305)
}

// sentLink is where a sent message is: Feishu's at the end of the chat (where a reply lands), else the source.
func sentLink(it *InboxItem) *InboxChainLink {
	if it.Mail != nil && len(it.Mail.UIDs) > 0 {
		return &InboxChainLink{Type: LinkSource, UID: it.Mail.UIDs[len(it.Mail.UIDs)-1]}
	}
	if it.Lark != nil && it.Last != "" {
		return &InboxChainLink{Type: LinkSource, Position: it.Last}
	}
	return sourceLink(it)
}

// noteHandling records that a processing conversation took the item. Under b.mu.
func (b *inboxBook) noteHandling(it *InboxItem, machineID, sessionID string, reused ...bool) {
	if slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == ChainHandling && e.Link != nil && e.Link.SessionID == sessionID
	}) {
		return
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainHandling, Text: i18n.T(b.userLang(), inboxcontext.HandlingChainKey(reused)),
		Link: &InboxChainLink{Type: LinkSession, MachineID: machineID, SessionID: sessionID}})
}

// atomOf is the item's atom: the source's stable key of the thing (a chat, a mail thread, a PR), with its source.
func atomOf(it *InboxItem) string {
	switch {
	case it.Group != nil:
		return it.Group.Connector + "\x00" + it.Group.Thread
	case it.Connector != nil:
		return it.Source + "\x00" + it.Connector.Thread
	case it.Mail != nil:
		return "mail\x00" + it.Mail.folderKey() + "\x00" + it.Mail.Thread
	}
	return it.Source + "\x00" + migratedThread(it)
}

// relate records that a and c are related across atoms (each lists the other); same-atom pairs are not. Under b.mu.
func relate(a, c *InboxItem) bool {
	if a == nil || c == nil || a == c || atomOf(a) == atomOf(c) {
		return false
	}
	var one, two bool
	a.Related, one = inboxcontext.AppendUniqueCapped(a.Related, 10, func(r InboxRelated) bool { return r.ID == c.ID }, InboxRelated{ID: c.ID, Title: c.Title, Source: c.Source})
	c.Related, two = inboxcontext.AppendUniqueCapped(c.Related, 10, func(r InboxRelated) bool { return r.ID == a.ID }, InboxRelated{ID: a.ID, Title: a.Title, Source: a.Source})
	return one || two
}

// status is the section of an open item ("" for a done one): a suggestion to act on, a failure, or something urgent
// the manager is still preparing is "Needs you"; the manager or its agent working, or a confirmed action waiting for the
// other side, is "In progress"; else the tier's.
func (it *InboxItem) status() string {
	var sugKind, handState string
	if it.Suggestion != nil {
		sugKind = it.Suggestion.Kind
	}
	if it.Handling != nil {
		handState = it.Handling.State
	}
	// Ordinary reply waits keep their section. A supervisor follow-up must
	// leave an urgent request visible even without a processing conversation.
	urgent := it.Urgent && (handState != HandlingWaiting || it.hasExternalReviewHistory())
	return inboxcontext.ItemStatus(it.open(), it.Tier, it.Suggestion != nil, sugKind, it.Handling != nil, handState, urgent)
}

// handled protects active work and pending decisions when filing or applying rules.
func (it *InboxItem) handled() bool { return it.Suggestion != nil || it.handlingActive() }

func (it *InboxItem) handlingActive() bool {
	h := it.Handling
	return h != nil && (h.State == HandlingLooking || h.State == HandlingAgent || h.State == HandlingWaiting)
}

// handlesNewMessages requires a processing owner. A pending suggestion alone can only wait for the user.
func (it *InboxItem) handlesNewMessages() bool {
	a := it.Agent
	if a != nil && a.SessionID == "" && a.State == AgentDrafted && it.Handling != nil && it.Handling.State == HandlingLooking {
		return false // an older reply mirror took over the queue before it had a session
	}
	return it.handlingActive() || a != nil && a.SessionID != "" &&
		(it.Suggestion != nil || it.Handling == nil && (a.State == AgentRunning || a.State == AgentDrafted))
}

// InboxMention binds an exact @name in a reply suggestion or reply attempt to a verified external user ID.
type InboxMention = connector.InboxMention

// InboxSuggestionLink is one structured external artifact link shown on a suggestion card.
type InboxSuggestionLink = assistantwire.InboxSuggestionLink

// The processing conversation bound to an event (InboxItem.Handling) and the manager's suggestion on it
// (InboxItem.Suggestion), docs/assistant/inbox.md "Events and handling chain".

// Handling states.
const (
	HandlingLooking = "looking" // the manager is on it ("In progress", "AI is looking")
	HandlingAgent   = "agent"   // a sub-session it started is working
	HandlingWaiting = "waiting" // a confirmed action went out: waiting for the other side
	HandlingDone    = "done"    // it finished this round (a suggestion out, or a conclusion)
	HandlingFailed  = "failed"  // failed or timed out: back to "Needs you" without a suggestion
)

// HandlingOwner is the only manager of phase 1.
const HandlingOwner = "manager"

// InboxHandling is the wire shape kept in assistantwire.
type InboxHandling = assistantwire.InboxHandling

// Suggestion kinds.
const (
	SuggestReply      = "reply"      // one message to send
	SuggestAgent      = "agent"      // an instruction for a new Agent
	SuggestHandoff    = "handoff"    // hand off to an existing conversation (main, leader, or linked task) (#13562)
	SuggestConclusion = "conclusion" // done: just read it
	SuggestTodo       = "todo"       // a to-do to add: Text its title, Due when (#6480)
)

// InboxSuggestion is the manager's one current suggestion on an event; Version bumps with every new one and a
// confirmation must name it.
type InboxSuggestion struct {
	Version  int    `json:"version"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	Note     string `json:"note,omitempty"`
	Handback bool   `json:"handback"`
	// Due is when a to-do suggestion is due: a day (2006-01-02, all day) or a moment (RFC 3339); "" none.
	Due       string `json:"due,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	// SessionID and TargetTitle name the existing conversation a handoff suggestion targets (#13562),
	// or the existing ChainAgent session an agent suggestion proposes continuing.
	// Conversation remains the author conversation that submitted a write-back suggestion.
	SessionID   string `json:"session_id,omitempty"`
	TargetTitle string `json:"target_title,omitempty"`
	// Tier, Model, and Readonly are optional launch routing metadata for a new kind="agent" suggestion.
	Tier     string                `json:"tier,omitempty"`
	Model    string                `json:"model,omitempty"`
	Readonly bool                  `json:"readonly,omitempty"`
	Mentions []InboxMention        `json:"mentions,omitempty"`
	Changes  []DocChange           `json:"changes,omitempty"`
	Links    []InboxSuggestionLink `json:"links,omitempty"`
	At       time.Time             `json:"at"`
	// AutoStartAt is when the server will automatically start a kind="agent" suggestion if the owner does not act first.
	AutoStartAt *time.Time `json:"auto_start_at,omitempty"`
	// AutoStartPaused explains why auto-start did not schedule ("work_hours" or "manual").
	AutoStartPaused string `json:"auto_start_paused,omitempty"`
	// TargetStale is set on the listed copy when this non-mail reply answers an earlier source position or destination.
	TargetStale bool `json:"target_stale,omitempty"`
	// Cwd is where an agent suggestion's Agent starts (the tool's cwd; "" home): kept, not listed.
	Cwd string `json:"cwd,omitempty"`
	// MailTarget is the message a reply suggestion answered when it was created: kept, not listed. Reading that mail
	// can leave an older unread one as the item's newest; confirmation must not silently answer that different one (#5471).
	MailTarget *inboxMailTarget `json:"mail_target,omitempty"`
	// Conversation is the conversation the event was handed to that handed this suggestion in (Hand to AI, inbox_handoff.go);
	// nil for the event's processing conversation. What the user does with it is told there, not to the processing one.
	Conversation *SessionRef `json:"conversation,omitempty"`
	// Owner and SourceOf bind an unsent reply to its author and source snapshot; persisted, not listed.
	Owner    *SessionRef `json:"owner,omitempty"`
	SourceOf string      `json:"source_of,omitempty"`
	// Reply policy fields are copied from the item by the server, never supplied by the drafting model.
	ReplyCategory     string `json:"reply_category,omitempty"`
	ReplyMode         string `json:"reply_mode,omitempty"`
	ReplyClassifiedOf string `json:"reply_classified_of,omitempty"`
	ReplyPolicyRev    string `json:"reply_policy_rev,omitempty"`
	ReplyReviewed     bool   `json:"reply_reviewed,omitempty"`
	// ReplyInstruction is the owner rewrite instruction whose generated replacement was already classified. It is
	// internal authorization provenance, not part of the physical send identity and not listed to clients.
	ReplyInstruction string `json:"reply_instruction,omitempty"`
	// ReplyPublicationFailed keeps a draft whose only publication write failed from becoming an owner-authored direct
	// reply after the store recovers. It is an internal fail-closed marker, never listed to clients.
	ReplyPublicationFailed bool `json:"reply_publication_failed,omitempty"`
	// OnDemand identifies model text returned by /draft. ReplyPublicationPending remains true in the first persisted
	// row and is cleared only by a separate successful commit, so a restart in the publication gap fails closed.
	OnDemand                 bool   `json:"on_demand,omitempty"`
	PublishedByExtension     string `json:"published_by_extension,omitempty"`
	PublishedByExtensionName string `json:"published_by_extension_name,omitempty"`
	ReplyPublicationPending  bool   `json:"reply_publication_pending,omitempty"`
	// ReplyPolicy binds an accepted reply suggestion to the compiled upstream policy snapshot; persisted, not listed.
	ReplyPolicy *InboxReplyPolicySnapshot `json:"reply_policy,omitempty"`
	// LintReport holds deterministic outbound voice-gate diagnostics for reply suggestions when non-empty.
	LintReport          *proto.VoiceLintReport `json:"lint_report,omitempty"`
	TelemetryLintReport *proto.VoiceLintReport `json:"telemetry_lint_report,omitempty"` // raw diagnostics; persisted, never listed
	ComposeAnnotated    bool                   `json:"compose_annotated,omitempty"`     // UI compose hints on LintReport; persisted, never listed
	ToneCard            proto.ToneCardRef      `json:"tone_card,omitzero"`              // the card its text was written with (#28985); persisted, never listed
	DraftSeq            int64                  `json:"draft_seq,omitempty"`             // send-fact sequence watermark at draft creation; persisted, never listed
	DraftSeqKnown       bool                   `json:"draft_seq_known,omitempty"`       // distinguishes captured zero watermark on empty DB from legacy unknown draft; persisted, never listed
	// InboxSuggestionOffers are the card's buttons (actions, inbox_offers.go, #19151): listed only, written by listed().
	assistantwire.InboxSuggestionOffers
}

// InboxHandoff is the wire shape kept in assistantwire.
type InboxHandoff = assistantwire.InboxHandoff
