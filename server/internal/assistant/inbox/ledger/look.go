package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/internal/door"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Look is a book as a test sets it up and reads it, without the lock: nothing else may use the book meanwhile. Only
// ledgertest can open one.
type Look struct{ book *Book }

// Look opens the book to ledgertest.
func (b *Book) Look(door.Key) Look { return Look{book: b} }

func (l Look) Items() map[string]*record.InboxItem         { return l.book.items }
func (l Look) SetItems(items map[string]*record.InboxItem) { l.book.items = items }
func (l Look) Mutes() []InboxMute                          { return l.book.mutes }
func (l Look) SetMutes(mutes []InboxMute)                  { l.book.mutes = mutes }
func (l Look) SetPolicies(policies []InboxPolicy)          { l.book.policies = policies }
func (l Look) SetLoaded(loaded bool)                       { l.book.loaded.Store(loaded) }
func (l Look) SetPurgedAt(at time.Time)                    { l.book.purgedAt = at }

// Marks are the generations of the items' changes.
func (l Look) Marks() map[string]uint64 { return l.book.mark }

// Telling says whether the number of items that need the user is being counted or told.
func (l Look) Telling() bool {
	l.book.countMu.Lock()
	defer l.book.countMu.Unlock()
	return l.book.counting.telling
}

// Reservation is the place of an item a test has set up as being started.
func (l Look) Reservation(it *record.InboxItem) *Reservation {
	return &Reservation{b: l.book, it: it, agent: it.Agent, turn: it.Agent.ProcessingTurn, version: record.ReplyPolicyContentVersion(it),
		carried: it.Agent.NotesTold(), seq: it.SuggestSeq}
}

// Speak has the book write for people in lang, whatever the user's language is.
func (l Look) Speak(lang i18n.Lang) { l.book.core = speaking{l.book.core, lang} }

type speaking struct {
	Core
	lang i18n.Lang
}

func (s speaking) Lang() i18n.Lang { return s.lang }

// Live is the item the inbox has now, to name it to other operations; false when it has none.
func (b *Book) Live(id string) (*record.InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return it, it != nil
}
