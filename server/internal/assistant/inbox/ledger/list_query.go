package ledger

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The read-only list query: the same window, duplicate projection, filters and ordering the root's list used,
// returning listed copies so callers never touch a live item. The conditions the routes applied in a predicate are
// data here, so no closure crosses the boundary.

// ListQuery is one list projection.
type ListQuery struct {
	all         bool
	omitFolded  bool
	source      string
	sourceLabel string
	scope       inboxread.ScopeMatcher
	hasScope    bool
	visCfg      *assistantwire.InboxVisibilityConfig
	allowed     map[string]bool
	applyVis    bool
}

// NewListQuery starts a list of all items (or only the newest window when all is false).
func NewListQuery(all bool) ListQuery { return ListQuery{all: all} }

// WithOmitFolded drops folded noise the way the list route does.
func (q ListQuery) WithOmitFolded() ListQuery { q.omitFolded = true; return q }

// WithSourceFilter keeps only the named source/label.
func (q ListQuery) WithSourceFilter(source, label string) ListQuery {
	q.source, q.sourceLabel = source, label
	return q
}

// WithScope keeps only the scope's whole sources and named channels.
func (q ListQuery) WithScope(scope inboxread.ScopeMatcher) ListQuery {
	q.scope, q.hasScope = scope, true
	return q
}

// WithVisibility applies the visibility boundary the route read.
func (q ListQuery) WithVisibility(cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) ListQuery {
	q.visCfg, q.allowed, q.applyVis = cfg, allowed, true
	return q
}

// ListResult is a list page and the moment it was read.
type ListResult struct {
	items []record.InboxItem
	asOf  time.Time
}

// Items are the listed copies.
func (r ListResult) Items() []record.InboxItem { return r.items }

// AsOf is the read moment.
func (r ListResult) AsOf() time.Time { return r.asOf }

// List projects the items under the query. It takes the items' lock for the whole read.
func (b *Book) List(q ListQuery) ListResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.core.Now()
	cutoff := now.Add(-KeepDone)
	cut := b.ListedDoneCut(cutoff, q.all)
	duplicates := record.BuildDuplicateIndex(b.items, q.all, cutoff, cut)
	out := make([]record.InboxItem, 0, len(b.items))
	for _, it := range b.items {
		if duplicates.Hidden(it.ID) || !cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.Connector != nil, cutoff, q.all) {
			continue
		}
		if q.omitFolded && !it.KeepWithoutFoldedNoise() {
			continue
		}
		if q.source != "" && q.source != it.Source || q.sourceLabel != "" && q.sourceLabel != it.SourceLabel {
			continue
		}
		if q.hasScope {
			channelID := ""
			if it.Connector != nil && it.Connector.Channel != nil {
				channelID = string(it.Connector.Channel.ID)
			}
			if !q.scope.Matches(it.Source, channelID) {
				continue
			}
		}
		if q.applyVis && !b.visibilityAllowedLocked(it, q.visCfg, q.allowed) {
			continue
		}
		it.Arrived(now)
		item := it.Listed()
		record.ApplyDuplicateLink(&item, duplicates)
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return inboxview.CompareListRows(out[i].UpdatedAt, out[i].ID, out[j].UpdatedAt, out[j].ID) < 0
	})
	return ListResult{items: out, asOf: now}
}
