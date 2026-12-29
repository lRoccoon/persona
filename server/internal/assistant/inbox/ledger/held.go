package ledger

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// The flows still in the assistant root look at the items, and change them, under the book's lock. They reach them
// through Held alone, so this file is all there is to take away: each function that uses it is listed by name with
// the step of #43790 that moves it, and with the last one the file goes.

// Held is the book while its items' lock is held. It stays valid only until Release.
type Held struct{ book *Book }

// Hold keeps the items still until Release, and waits for whoever holds them now. Nothing may wait or call out
// in between.
func (b *Book) Hold() { b.mu.Lock() }

// Release ends the hold.
func (b *Book) Release() { b.mu.Unlock() }

// Held is the hold under way, the caller's own or that of the function that called it. Asking without one is a defect.
func (b *Book) Held() Held {
	if !b.mu.held {
		defect.Raise("ledger.Book.Held", "nobody holds the items")
	}
	return Held{book: b}
}

// Items are the live items by id. Only the book adds and removes them.
func (h Held) Items() map[string]*record.InboxItem { return h.book.items }

// Round is the running round; nil when none runs.
func (h Held) Round() *Round { return h.book.batch }

// Memo is the list's kept bytes.
func (h Held) Memo() *inboxview.ListMemo[record.InboxItem] { return &h.book.listMemo }

// Mutes, Policies and RuleVisibility are the user's rules, and what the rules an extension made may see.
func (h Held) Mutes() []InboxMute { return h.book.mutes }

func (h Held) Policies() []InboxPolicy { return h.book.policies }

// Filing says whether a filing of the item has not settled yet.
func (h Held) Filing(id string) bool { return h.book.filing[id] != nil }

// reopenPendingLocked says whether a filed item may come back open once the requests under way settle: one of them
// reopens it, or its stored row is still open. The caller holds mu.
func (b *Book) reopenPendingLocked(it *record.InboxItem) bool {
	if !b.filingHoldsIDLocked(it.ID) {
		return false
	}
	for w := b.filing[it.ID]; w != nil && (!w.settled || w.failed); w = w.previousWrite {
		if !w.settled && w.applied.DoneAt == nil {
			return true
		}
	}
	committed, _ := b.filingSnapshot(it, nil)
	return committed.Open()
}
