package ledger

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A confirmed reply goes out only between two operations: its reservation is stored first, and its outcome is settled
// after. Whoever sends holds no lock of the book meanwhile.

// reserveReply stores the attempt it holds as sending. A nil failure map alone is no proof: a save may skip an
// unloaded, forgotten or replaced item, or have no store. When it was not stored the attempt is a failure the user may
// retry, and the error is record.ErrReplyUnrecorded, ErrNoItem when the item left the inbox, or record.ErrSuggestionStale when
// another took its place. It returns the item as listed then.
func (b *Book) reserveReply(ctx context.Context, it *record.InboxItem, a *record.InboxSuggestionAttempt) (record.InboxItem, error) {
	stored := false
	if b.store() != nil && b.Loaded() {
		b.SavePrepared(ctx, []*record.InboxItem{it}, nil, func(failed map[string]bool) {
			stored = !failed[it.ID] && b.items[it.ID] == it && record.SuggestionAttempt(it, a.Version) == a && a.Sending() && a.Status == record.SuggestionSending
		})
	}
	if stored {
		return record.InboxItem{}, nil
	}
	b.mu.Lock()
	a.Status, a.Retryable, a.Code, a.At = record.SuggestionFailed, true, assistantwire.CodeInboxSendUnrecorded, b.core.Now().UTC()
	a.SenderEnded()
	live := b.items[it.ID]
	it.SettleReplyAliases(a, live == it)
	out := record.InboxItem{}
	if live != nil {
		out = live.Listed()
	}
	b.mu.Unlock()
	switch live {
	case nil:
		return out, ErrNoItem
	case it:
		b.Save(context.WithoutCancel(ctx), []*record.InboxItem{it})
		return out, record.ErrReplyUnrecorded()
	}
	return out, record.ErrSuggestionStale
}

// ReplyOutcome is how an attempt ended.
type ReplyOutcome struct {
	status, code string
	retryable    bool
	retryAfter   int
}

// NewReplyOutcome is an outcome in the attempt's words: sent, failed (for code; nothing went out) or unknown.
func NewReplyOutcome(status, code string, retryable bool, retryAfter int) ReplyOutcome {
	return ReplyOutcome{status: status, code: code, retryable: retryable, retryAfter: retryAfter}
}

// SettledReply is what settling an attempt did.
type SettledReply struct {
	item    record.InboxItem
	applied bool
	tell    bool
	note    *record.InboxNote
}

// Item is the item as listed after the save.
func (r SettledReply) Item() record.InboxItem { return r.item }

// Applied reports whether the attempt still was the item's reply and nothing changed the item during the save.
func (r SettledReply) Applied() bool { return r.applied }

// Tell reports whether the item's processing conversation has something to hear.
func (r SettledReply) Tell() bool { return r.tell }

// HandoffNote is what the conversation the item was handed to is told; nil when it was not handed.
func (r SettledReply) HandoffNote() *record.InboxNote { return r.note }

// Settle records how the attempt ended, on its receipts and, while it still is the item's reply, on the item:
// a sent one waits for the other side, or files an item another conversation answered for. A completed send is never
// rolled back if the save fails. Its stored reservation still carries the original identity and becomes unknown after
// a reload, rather than permitting a second send under a new one.
func (c *Confirmation) Settle(ctx context.Context, o ReplyOutcome, now time.Time, loc *time.Location) SettledReply {
	b, it, a := c.b, c.it, c.a
	b.mu.Lock()
	live := b.items[it.ID] == it
	r := SettledReply{applied: live && it.AttemptInForce(a)}
	a.Status, a.Code, a.Retryable, a.RetryAfter, a.At = o.status, o.code, o.retryable, o.retryAfter, now
	a.SenderEnded()
	// These receipts describe the same physical send, not fresh attempts. Applied above still protects newer work.
	it.SettleReplyAliases(a, live)
	if r.applied {
		if o.status == record.SuggestionSent {
			r.tell, r.note = b.replySentLocked(it, a, now, loc)
		} else {
			b.replyFailedLocked(it, a, "assistant-inbox_chain.failed_send", now)
		}
	}
	mark, _ := b.touchIfCurrent(it)
	if kept := b.items[it.ID]; kept != nil {
		r.item = kept.Listed()
	}
	b.mu.Unlock()
	b.Save(context.WithoutCancel(ctx), []*record.InboxItem{it})
	b.mu.Lock()
	defer b.mu.Unlock()
	r.applied = r.applied && b.sameMark(it, mark)
	if kept := b.items[it.ID]; kept != nil {
		r.item = kept.Listed()
	}
	return r
}

func (b *Book) replySentLocked(it *record.InboxItem, a *record.InboxSuggestionAttempt, now time.Time, loc *time.Location) (tell bool, note *record.InboxNote) {
	sent := a.SentNote()
	it.ResetFollowChecks()
	it.Suggestion, it.ReplyInstruction = nil, nil
	b.ChainAdd(it, record.ConfirmedEntry(b.UserLang(), a.Text, sent.Edited, now))
	b.NoteSentLocked(it, now)
	if a.Conversation != nil {
		it.Done(now, "replied")
		return b.CloseHandling(it, "replied", now), &sent
	}
	if it.Agent == nil {
		it.Agent = &record.InboxAgent{State: record.AgentSkipped}
	}
	it.Agent.SentOf = it.Last
	b.WaitForOtherSideLocked(it, record.DefaultFollow(now), record.ViaUser, now, loc, false)
	it.Tell(sent, false, now)
	return true, nil
}

// replyFailedLocked puts the item back to the user when its own conversation wrote the reply. The caller holds mu.
func (b *Book) replyFailedLocked(it *record.InboxItem, a *record.InboxSuggestionAttempt, reasonKey string, now time.Time) {
	reason := i18n.T(b.UserLang(), reasonKey)
	if a.Conversation == nil {
		if it.Agent != nil {
			it.Agent.Wake = false
		}
		it.DropWakes()
		it.SetHandling(record.HandlingFailed, reason, now)
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainFailed, At: now, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.failed"), Detail: reason})
}

// NoteSentLocked records a message Persona sent for the item. A draft handed to the composer is the next send's at most,
// never a later one's (#28305). The caller holds mu.
func (b *Book) NoteSentLocked(it *record.InboxItem, at time.Time) {
	b.ChainAdd(it, it.SentEntry(b.UserLang(), at))
	it.HandedDrafts, it.HandedCards = nil, nil
}

// WaitForOtherSideLocked has the item wait, as follow says, until the other side answers or it is time to look again.
// The caller holds mu.
func (b *Book) WaitForOtherSideLocked(it *record.InboxItem, follow *assistantwire.InboxFollow, via string, now time.Time, loc *time.Location, clearTurn bool) {
	if it.Follow != nil {
		follow.Checks = it.Follow.Checks
	}
	follow.Due, it.Follow = false, follow
	if clearTurn && it.Agent != nil {
		it.Agent.Wake, it.Agent.Back = false, ""
	}
	it.SetHandling(record.HandlingWaiting, "", now)
	key, args := "waiting_reply", i18n.Args{"at": follow.CheckAt.In(loc).Format("01-02 15:04")}
	if follow.Who != "" {
		key, args["who"] = "waiting_who", follow.Who
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainWaiting, At: now.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain."+key, args), Detail: follow.Next, Via: via})
}

// SettleSentMessage does to the open items of a chat what a message that went out there means for their drafts.
func (b *Book) SettleSentMessage(ctx context.Context, m record.SentMessage, now time.Time) {
	var there []*record.InboxItem
	var writes []*Write
	b.mu.Lock()
	for _, it := range b.items {
		if m.Reach(it) {
			there = append(there, it)
		}
	}
	for _, it := range there {
		w := BeginWrite(it)
		if m.Settle(it, len(there) == 1, now) {
			b.Settle(w)
			writes = append(writes, w)
		}
	}
	b.mu.Unlock()
	if len(writes) > 0 {
		b.SaveWrites(ctx, writes, "send fact settlement")
	}
}
