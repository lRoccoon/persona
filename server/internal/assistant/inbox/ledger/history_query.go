package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The done-history reads the book holds in memory: per-day counts and one ordered page. The database pages are read
// by the root through the store; these are the no-database path and the in-memory half of a database page.

// DoneDays counts the done items per calendar day in loc, newest day first, as the database counts them. It returns
// value rows, not live items.
func (b *Book) DoneDays(loc *time.Location, connectors, extVis bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) []db.InboxDay {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.DoneDaysLocked(loc, connectors, extVis, visCfg, allowed)
}

// DoneDaysLocked is DoneDays for a caller that already holds mu.
func (b *Book) DoneDaysLocked(loc *time.Location, connectors, extVis bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) []db.InboxDay {
	return inboxcontext.CollectDoneTimes(b.items, loc, func(it *record.InboxItem) (*time.Time, bool) {
		ok := it.DoneAt != nil && (connectors || it.Connector == nil) && (!extVis || b.visibilityAllowedLocked(it, visCfg, allowed))
		return it.DoneAt, ok
	}, func(day string, count int) db.InboxDay { return db.InboxDay{Day: day, Count: count} })
}

// StoredShown normalizes a row read from the store as the book would and returns its shown copy, without adding the
// row to the live book. It takes the items' lock for the normalization the flows run under.
func (b *Book) StoredShown(it *record.InboxItem) record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Stored(it)
	return it.Shown()
}

// StoredListedIfVisible normalizes one decoded store row and returns its listed copy when the visibility boundary
// allows it. It takes the lock per row; the row is private to the decode.
func (b *Book) StoredListedIfVisible(it *record.InboxItem, extVis bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (record.InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Stored(it)
	if extVis && !b.visibilityAllowedLocked(it, visCfg, allowed) {
		return record.InboxItem{}, false
	}
	return it.Listed(), true
}

// DoneItems lists one page of the done items memory holds, ordered as the database orders them (done_at, id). It
// returns listed copies.
func (b *Book) DoneItems(q db.InboxDoneQuery, extVis bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) []record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.DoneItemsLocked(q, extVis, visCfg, allowed)
}

// DoneItemsLocked is DoneItems for a caller that already holds mu.
func (b *Book) DoneItemsLocked(q db.InboxDoneQuery, extVis bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) []record.InboxItem {
	all := make([]*record.InboxItem, 0, len(b.items))
	for _, it := range b.items {
		all = append(all, it)
	}
	kept := inboxcontext.SelectDoneItems(all, q.Limit, q.Before, q.BeforeID, func(it *record.InboxItem) bool {
		if it.DoneAt == nil || (!q.Connectors && it.Connector != nil) || !q.Matches(it.Source, it.SourceLabel) {
			return false
		}
		return !extVis || b.visibilityAllowedLocked(it, visCfg, allowed)
	}, func(it *record.InboxItem) time.Time { return *it.DoneAt }, func(it *record.InboxItem) string { return it.ID })
	out := make([]record.InboxItem, 0, len(kept))
	for _, it := range kept {
		out = append(out, it.Listed())
	}
	return out
}
