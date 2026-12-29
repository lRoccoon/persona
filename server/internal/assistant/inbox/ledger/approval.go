package ledger

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ReplyOverdue is how long a reply may wait for the user's word before the user is reminded.
const ReplyOverdue = 4 * time.Hour

// approvalMark is the exact suggestion, receipt and explanation a save staged. Saving lets mu go while the storage is in
// flight: undo and notification receipts may touch only these, not a replacement that happens to reuse its version and
// time.
type approvalMark struct {
	suggestion *record.InboxSuggestion
	agent      *record.InboxAgent
	receipt    *record.InboxReplyApproval
	value      string
}

func approvalMarkOf(it *record.InboxItem) approvalMark {
	note := ""
	if it.Agent != nil {
		note = it.Agent.Note
	}
	raw, _ := json.Marshal(struct {
		Suggestion                     *record.InboxSuggestion
		Receipt                        *record.InboxReplyApproval
		Urgent                         bool
		Reason, Last, Tier, MergedInto string
		DoneAt                         *time.Time
		Chain                          []record.InboxChainEntry
		AgentNote                      string
	}{record.CurrentSuggestion(it), it.ReplyApproval, it.Urgent, it.Reason, it.Last, it.Tier, it.MergedInto, it.DoneAt, it.Chain, note})
	return approvalMark{suggestion: it.Suggestion, agent: it.Agent, receipt: it.ReplyApproval, value: string(raw)}
}

func (b *Book) holdsApproval(m approvalMark, it *record.InboxItem) bool {
	return b.isCurrent(it) && m == approvalMarkOf(it)
}

// approvalUndo is what a reminder changes, to put it back when its row was not stored.
type approvalUndo struct {
	receipt      *record.InboxReplyApproval
	urgent       bool
	reason       string
	chain        []record.InboxChainEntry
	note, legacy string
}

func approvalUndoOf(it *record.InboxItem) approvalUndo {
	u := approvalUndo{receipt: it.ReplyApproval, urgent: it.Urgent, reason: it.Reason, chain: slices.Clone(it.Chain)}
	if it.Suggestion != nil {
		u.note = it.Suggestion.Note
	}
	if it.Agent != nil {
		u.legacy = it.Agent.Note
	}
	return u
}

func (u approvalUndo) restore(it *record.InboxItem) {
	it.ReplyApproval, it.Urgent, it.Reason, it.Chain = u.receipt, u.urgent, u.reason, u.chain
	if it.Suggestion != nil {
		it.Suggestion.Note = u.note
	}
	if it.Agent != nil {
		it.Agent.Note = u.legacy
	}
}

// OverdueReply is a reply that waited too long for the user's word.
type OverdueReply struct {
	b            *Book
	it           *record.InboxItem
	version      int
	text, url    string
	conversation string
	changed      bool
	notify       bool
	undo         approvalUndo
	mark         approvalMark
}

func (r *OverdueReply) ItemID() string { return r.it.ID }
func (r *OverdueReply) Version() int   { return r.version }

// Text explains it, and URL is where the matter is.
func (r *OverdueReply) Text() string { return r.text }
func (r *OverdueReply) URL() string  { return r.url }

// Conversation is the one that wrote the reply.
func (r *OverdueReply) Conversation() string { return r.conversation }

// Current reports whether the reply still waits as it did.
func (r *OverdueReply) Current() bool {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return r.b.holdsApproval(r.mark, r.it)
}

// OverdueReplies makes the replies urgent that waited too long, with a source-linked explanation, and returns those the
// user is to be told of. Drafts have one home, the item: there is no second decision, the draft's text stays, and
// nothing is sent to the other person. A reply that was answered loses its explanation first.
func (b *Book) OverdueReplies(ctx context.Context, now time.Time) []*OverdueReply {
	b.clearAnswered(ctx)
	var found []*OverdueReply
	b.mu.Lock()
	for _, it := range b.items {
		if r := b.overdueLocked(it, now); r != nil {
			found = append(found, r)
		}
	}
	b.mu.Unlock()
	changed := map[string]*OverdueReply{}
	var items []*record.InboxItem
	for _, r := range found {
		if r.changed {
			changed[r.it.ID], items = r, append(items, r.it)
		}
	}
	failed := b.SaveUndo(ctx, items, func(failed map[string]bool) {
		for id, r := range changed {
			if failed[id] && b.holdsApproval(r.mark, r.it) {
				r.undo.restore(r.it)
			}
		}
	})
	return slices.DeleteFunc(found, func(r *OverdueReply) bool { return !r.notify || failed[r.it.ID] })
}

func (b *Book) overdueLocked(it *record.InboxItem, now time.Time) *OverdueReply {
	g, receipt := record.CurrentSuggestion(it), it.ReplyApproval
	if !it.Open() || it.Tier == record.TierNoise || g == nil || g.Kind != record.SuggestReply || g.At.IsZero() || now.Before(g.At.Add(ReplyOverdue)) {
		return nil
	}
	same := receipt != nil && receipt.Version == g.Version
	repair := it.Suggestion == nil && same && !strings.Contains(g.Note, receipt.Explanation)
	if same && receipt.Notified && !repair {
		return nil
	}
	since := g.At
	if !it.UpdatedAt.IsZero() && it.UpdatedAt.Before(since) {
		since = it.UpdatedAt
	}
	text := i18n.T(b.UserLang(), "assistant-commitments.approval_overdue", i18n.Args{"hours": max(0, int(now.Sub(since)/time.Hour))})
	link := record.SourceLink(it).URL
	if link == "" {
		link = "/inbox/" + it.ID
	}
	r := &OverdueReply{b: b, it: it, version: g.Version, text: text, url: link, notify: !same || !receipt.Notified, undo: approvalUndoOf(it)}
	if g.Conversation != nil {
		r.conversation = g.Conversation.SessionID
	} else if it.Agent != nil {
		r.conversation = it.Agent.SessionID
	}
	switch {
	case !same:
		n := &record.InboxReplyApproval{Version: g.Version, PreviousUrgent: it.Urgent, PreviousReason: it.Reason, Explanation: text, NoteSuffix: "\n" + text, LegacyNote: it.Suggestion == nil}
		it.ReplyApproval = n
		it.Urgent, it.Reason = true, text
		g.Note += n.NoteSuffix
		if it.Suggestion == nil {
			it.Agent.Note = g.Note // record.LegacySuggestion is a projection, not the stored draft
		}
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainCheck, At: now.UTC(), Text: text, Detail: link, Link: record.FirstLink(it), Via: record.ViaAssistant})
		n.ChainID = it.Chain[len(it.Chain)-1].ID
		r.changed = true
	case repair:
		// Older receipts may be durable even though only a temporary note was edited.
		n := *receipt
		n.NoteSuffix, n.LegacyNote = "\n"+receipt.Explanation, true
		it.ReplyApproval = &n
		it.Agent.Note = g.Note + n.NoteSuffix
		r.changed = true
	}
	if r.changed {
		b.Touched(it.ID)
	}
	r.mark = approvalMarkOf(it)
	return r
}

// Told remembers that the user was told of the reply.
func (r *OverdueReply) Told(ctx context.Context) {
	b, it := r.b, r.it
	b.mu.Lock()
	if !b.holdsApproval(r.mark, it) {
		b.mu.Unlock()
		return
	}
	before := it.ReplyApproval
	n := *before
	n.Notified = true
	it.ReplyApproval = &n
	b.Touched(it.ID)
	mark := approvalMarkOf(it)
	b.mu.Unlock()
	b.SaveUndo(ctx, []*record.InboxItem{it}, func(failed map[string]bool) {
		if failed[it.ID] && b.holdsApproval(mark, it) {
			it.ReplyApproval = before
		}
	})
}

// clearAnswered takes the explanation off the items whose reply does not wait any more.
func (b *Book) clearAnswered(ctx context.Context) {
	type cleared struct {
		undo approvalUndo
		mark approvalMark
	}
	was := map[*record.InboxItem]cleared{}
	var items []*record.InboxItem
	b.mu.Lock()
	for _, it := range b.items {
		r, g := it.ReplyApproval, record.CurrentSuggestion(it)
		if r == nil || it.Open() && it.Tier != record.TierNoise && g != nil && g.Kind == record.SuggestReply && g.Version == r.Version {
			continue
		}
		c := cleared{undo: approvalUndoOf(it)}
		if r.NoteSuffix != "" {
			if it.Suggestion != nil {
				it.Suggestion.Note = strings.TrimSuffix(it.Suggestion.Note, r.NoteSuffix)
			}
			if it.Agent != nil && r.LegacyNote {
				it.Agent.Note = strings.TrimSuffix(it.Agent.Note, r.NoteSuffix)
			}
		}
		if r.ChainID != "" {
			it.Chain = slices.DeleteFunc(it.Chain, func(e record.InboxChainEntry) bool {
				return e.ID == r.ChainID && e.Kind == record.ChainCheck && e.Text == r.Explanation
			})
		}
		if it.Reason == r.Explanation {
			it.Urgent, it.Reason = r.PreviousUrgent, r.PreviousReason
		}
		it.ReplyApproval = nil
		b.Touched(it.ID)
		c.mark = approvalMarkOf(it)
		was[it], items = c, append(items, it)
	}
	b.mu.Unlock()
	b.SaveUndo(ctx, items, func(failed map[string]bool) {
		for it, c := range was {
			if failed[it.ID] && b.holdsApproval(c.mark, it) {
				c.undo.restore(it)
			}
		}
	})
}
