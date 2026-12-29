package ledger

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ExternalGroups projects the external-reference group rows of the visible, non-merged items at now and groups
// them for the external groups route. The duplicate index and the done window are the same as the list's.
func (b *Book) ExternalGroups(q inboxview.GroupQuery, now time.Time, cfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) []assistantwire.InboxExternalGroup {
	b.mu.Lock()
	defer b.mu.Unlock()
	cutoff := now.Add(-KeepDone)
	duplicates := record.BuildDuplicateIndex(b.items, q.AllSources(), cutoff, b.ListedDoneCut(cutoff, q.AllSources()))
	var rows []inboxview.GroupRow
	for _, it := range b.items {
		if it == nil || it.MergedInto != "" || duplicates.Hidden(it.ID) ||
			!b.visibilityAllowedLocked(it, cfg, providerAllowed) {
			continue
		}
		if !q.AllSources() && it.Connector != nil {
			continue
		}
		if !it.Open() && (!q.IncludeDone() || it.DoneAt.Before(cutoff)) {
			continue
		}
		var urls []string
		if it.Connector != nil {
			urls = inboxview.ConnectorGroupURLs(it.Connector.URL, it.Connector.OpenURL, it.Connector.Tags)
		}
		summary := it.Summary
		if summary == "" {
			summary = it.Preview
		}
		rows = append(rows, inboxview.NewGroupRow(
			assistantwire.ExternalInboxItemID(it.ID), it.Source, it.Kind, it.Title, it.Sender,
			it.Tier, summary, it.UpdatedAt, it.Open(),
			assistantwire.TaskInboxVersion(record.VersionOf(it)),
			slices.Clone(it.ExternalPath), urls, []string{it.Title, it.Summary, it.Preview},
		))
	}
	return inboxview.GroupByExternalRef(rows, q.Ref(), q.MinItems())
}
