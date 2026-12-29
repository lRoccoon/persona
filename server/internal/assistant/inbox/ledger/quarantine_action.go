package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The retroactive visibility quarantine: when a source boundary changes, every item the boundary excludes is marked
// and its active handling is released in the same pass. The ledger stages the writes under the lock; the root saves
// them and keeps the provider authorization outside.

// QuarantineVisibility stages the excluded items' marker and release writes. Items already excluded with no active or
// pending work are skipped. The caller saves the returned writes.
func (b *Book) QuarantineVisibility(cfg *assistantwire.InboxVisibilityConfig, now time.Time) []*Write {
	b.mu.Lock()
	defer b.mu.Unlock()
	var writes []*Write
	for _, it := range b.items {
		if !b.VisibilityWithMembersExcludedLocked(it, cfg) {
			continue
		}
		active, pending := it.QuarantineReleaseState()
		if it.VisibilityExcluded && !active && !pending {
			continue
		}
		w := BeginWrite(it)
		it.VisibilityExcluded = true
		if active {
			it.SetHandling(record.HandlingDone, "", now)
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainConcluded, At: now.UTC(),
				Text: i18n.T(b.UserLang(), "assistant-inbox_agent.never")})
		}
		it.QuarantineDetach()
		b.Settle(w)
		writes = append(writes, w)
	}
	return writes
}

// ModelVisibilityFacts authorizes one item before a model prompt is built from its content. A stored row of the same
// id wins over the transient item the caller built for a dry run; when nothing is stored the passed item is judged
// as it is. It returns the source the provider check must use and whether the boundary allows the item.
func (b *Book) ModelVisibilityFacts(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig) (source string, allowed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if stored := b.items[it.ID]; stored != nil {
		it = stored
	}
	return it.Source, b.visibilityAllowedLocked(it, cfg, nil)
}
