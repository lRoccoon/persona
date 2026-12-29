package assistant

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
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

)

// Chain entry kinds (InboxChainEntry.Kind).
const (
	ChainMerged = record.ChainMerged // rows merged by hand, or split again (inbox_merge.go)

	ChainHandling   = record.ChainHandling
	ChainSent       = record.ChainSent
	ChainAgent      = record.ChainAgent
	ChainConfirmed  = record.ChainConfirmed
	ChainRejected   = record.ChainRejected
	ChainInstructed = record.ChainInstructed

	ChainFailed = record.ChainFailed

	// Following up (docs/assistant/inbox.md "Following up"): drawn from text with a generic icon by apps from before.
	ChainReopened     = record.ChainReopened     // new messages reopened a handled event
	ChainWaiting      = record.ChainWaiting      // the processing conversation waits on the other side, until a time to look again
	ChainCheck        = record.ChainCheck        // it was looked at again when that time came
	ChainAgentStopped = record.ChainAgentStopped // an Agent started for it stopped, with its last words
	ChainReported     = record.ChainReported     // a step the assistant or an Agent says it took, which the program did not see
)

// Where a chain entry's step happened (InboxChainEntry.Via): a source's id (the item's Source, or another source's),
// or one of these. Absent on entries from before: the apps go by the kind.
const (
	ViaAgent = record.ViaAgent // an Agent session

	ViaUser = record.ViaUser // the user, in Persona
)

// DoneByMuted is a done chain entry's By value for filing by a mute. It is not a done_by value: muted items keep done_by "read".
const DoneByMuted = "muted"

const (
	chainMax         = record.ChainMax
	chainMessagesMax = 10  // messages a received entry carries
	chainMessageText = 200 // characters of one
)

// Link types of a chain entry.
const (
	LinkSession = record.LinkSession
	LinkItem    = "item"
	LinkTodo    = "todo" // a to-do the row was turned into (inbox_todo.go, #6480)
)

// InboxChainMessage is one message of a received batch.
type InboxChainMessage = assistantwire.InboxChainMessage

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
	defer it.DropNewestText()
	if it.Last == prev.last && prev.last != "" {
		return
	}
	// followMerged consumes this per-round fact before the next collection. Unlike a timestamp comparison with the
	// survivor, it proves that this member itself advanced even when its source event is older than the survivor's.
	it.InvalidateExternalReview()
	it.MarkReceived()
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
	e.Text = record.ReceivedText(b.UserLang(), it, n, e.Sender)
	switch {
	case it.Lark != nil:
		e.Link = &InboxChainLink{Type: LinkSource, Position: batchStart(it, prev, n, fresh)}
	case it.Mail != nil:
		e.Link = &InboxChainLink{Type: LinkSource, UID: inboxcontext.FirstNewMailUID(it.Mail.UIDs, prev.uids)}
	default:
		e.Link = record.SourceLink(it)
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
		b.Relist(it.ID)
		last.Count += e.Count
		last.At, last.Via = e.At, e.Via
		if last.Sender != e.Sender {
			last.Sender = ""
		}
		last.Text = record.ReceivedText(b.UserLang(), it, last.Count, last.Sender)
		last.Messages = inboxcontext.TailSlice(append(slices.Clone(last.Messages), e.Messages...), chainMessagesMax)
		return
	}
	b.ChainAdd(it, e)
}

func batchStart(it *InboxItem, prev inboxSeen, n int, fresh bool) string {
	return inboxview.LarkBatchStart(it.Lark.StartPosition, it.Last, prev.last, n, fresh)
}

func contextMessages(context string, n int) []InboxChainMessage {
	return inboxcontext.MapSlice(inboxview.ParseContextMessages(context, n, chainMessageText), func(p [2]string) InboxChainMessage {
		return InboxChainMessage{Sender: p[0], Text: p[1]}
	})
}

// doneByManager is done_by for an item the manager concluded needs nothing.
const doneByManager = record.DoneByManager

// noteSelfReplied records that the user answered in the source itself, not through Persona. Under b.mu.
func (b *inboxBook) noteSelfReplied(it *InboxItem, at time.Time) {
	b.ChainAdd(it, InboxChainEntry{Kind: ChainSelfReplied, At: at.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.self_replied", i18n.Args{"source": b.sourceName(it.Source)}), Link: &InboxChainLink{Type: LinkSource}})
}

// InboxMention binds an exact @name in a reply suggestion or reply attempt to a verified external user ID.
type InboxMention = connector.InboxMention

// InboxSuggestionLink is one structured external artifact link shown on a suggestion card.
type InboxSuggestionLink = assistantwire.InboxSuggestionLink

// The processing conversation bound to an event (InboxItem.Handling) and the manager's suggestion on it
// (InboxItem.Suggestion), docs/assistant/inbox.md "Events and handling chain".

// Handling states.
const (
	HandlingFailed = record.HandlingFailed // failed or timed out: back to "Needs you" without a suggestion
)

// InboxHandling is the wire shape kept in assistantwire.
type InboxHandling = assistantwire.InboxHandling

// Suggestion kinds.
const (
	SuggestAgent      = record.SuggestAgent
	SuggestHandoff    = record.SuggestHandoff
	SuggestConclusion = record.SuggestConclusion // done: just read it
	SuggestTodo       = record.SuggestTodo
)

// InboxHandoff is the wire shape kept in assistantwire.
type InboxHandoff = assistantwire.InboxHandoff
