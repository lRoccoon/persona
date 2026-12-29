package ledger

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The user's bulk filing and move-back: every target is checked, changed, settled and saved here in one pass, with the
// same per-row skip/failed outcomes the root route turned into its reply. The root restores done rows from history and
// runs the task/todo side effects after the save; this owns the items and their filings.

// Bulk actions (POST /api/v1/inbox/bulk).
const (
	BulkDone    = "done"
	BulkDismiss = "dismiss"
	BulkReopen  = "reopen" // move back / undo
	BulkTodo    = "todo"
	BulkTask    = "task"
)

// Why a bulk target was left as it was.
const (
	BulkSkipMissing = "missing" // no such item (forgotten, or never there)
	BulkSkipChanged = "changed" // new messages came into it after the list the user acted on
)

// BulkTarget is one requested row with the version the list carried; an empty version skips the check.
type BulkTarget struct {
	id      string
	version string
}

// NewBulkTarget builds one requested row.
func NewBulkTarget(id, version string) BulkTarget { return BulkTarget{id: id, version: version} }

// ID is the requested row.
func (t BulkTarget) ID() string { return t.id }

// Version is the list's version; empty skips the check.
func (t BulkTarget) Version() string { return t.version }

// BulkSkip names a target left out and why.
type BulkSkip struct {
	id     string
	reason string
}

// ID is the skipped target.
func (s BulkSkip) ID() string { return s.id }

// Reason is BulkSkipMissing or BulkSkipChanged.
func (s BulkSkip) Reason() string { return s.reason }

// BulkParams is one bulk request. Its fields stay unexported: the root assembles it through the constructor and the
// With setters, so the ledger exports no field record.
type BulkParams struct {
	action      string
	targets     []BulkTarget
	filter      *inboxreconcile.BulkFilter
	asOf        time.Time
	now         time.Time
	visCfg      *assistantwire.InboxVisibilityConfig
	allowed     map[string]bool
	extVis      bool
	todoOf      map[string]string
	archiveIDOf map[string]string
	exact       bool // only the row whose version and archive entry are the given ones
}

// NewBulkParams starts a bulk request for the action and targets at now.
func NewBulkParams(action string, targets []BulkTarget, now time.Time) BulkParams {
	return BulkParams{action: action, targets: targets, now: now}
}

// WithFilter sets the filter and the arrival cutoff.
func (p BulkParams) WithFilter(f *inboxreconcile.BulkFilter, asOf time.Time) BulkParams {
	p.filter, p.asOf = f, asOf
	return p
}

// WithVisibility sets the visibility snapshot a filtered request was read with.
func (p BulkParams) WithVisibility(cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) BulkParams {
	p.visCfg, p.allowed, p.extVis = cfg, allowed, ext
	return p
}

// WithTodoOf maps each target to the to-do or task it became.
func (p BulkParams) WithTodoOf(todoOf map[string]string) BulkParams { p.todoOf = todoOf; return p }

// WithArchive sets the task bridge's exact undo credential per target.
func (p BulkParams) WithArchive(archiveIDOf map[string]string) BulkParams {
	p.archiveIDOf, p.exact = archiveIDOf, true
	return p
}

// BulkResult is what a bulk pass did.
type BulkResult struct {
	changed    []record.InboxItem
	unchanged  []string
	skipped    []BulkSkip
	failed     []string
	settledIDs []string
}

// Changed are the items this request moved (done or back), as listed now.
func (r BulkResult) Changed() []record.InboxItem { return r.changed }

// Unchanged were already in the state asked for.
func (r BulkResult) Unchanged() []string { return r.unchanged }

// Skipped are the targets left out.
func (r BulkResult) Skipped() []BulkSkip { return r.skipped }

// Failed are the ids whose write could not be stored or confirmed while another filing is pending.
func (r BulkResult) Failed() []string { return r.failed }

// SettledIDs are the done/dismiss ids that stored, for the root's spawned-to-do reconciliation.
func (r BulkResult) SettledIDs() []string { return r.settledIDs }

// matchesBulkFilterLocked reports whether an item satisfies the bulk filter and is open or has a reopen pending.
// The caller holds mu.
func (b *Book) matchesBulkFilterLocked(it *record.InboxItem, f *inboxreconcile.BulkFilter) bool {
	if !f.MatchItem(true, it.Connector != nil, it.Source, it.Account, it.Tier, it.Kind) {
		return false
	}
	if it.Open() {
		return true
	}
	return b.reopenPendingLocked(it)
}

// BulkApply checks, changes, settles and saves the bulk targets. The save runs outside the items' lock as the root
// did; the outcome is read back under the lock.
func (b *Book) BulkApply(ctx context.Context, p BulkParams) BulkResult {
	done := p.action != BulkReopen
	out := BulkResult{changed: []record.InboxItem{}, unchanged: []string{}, skipped: []BulkSkip{}, failed: []string{}}
	b.mu.Lock()
	targets := p.targets
	if p.filter != nil {
		targets = nil
		for _, it := range b.items {
			if p.extVis && !b.visibilityAllowedLocked(it, p.visCfg, p.allowed) {
				continue
			}
			if b.matchesBulkFilterLocked(it, p.filter) {
				if it.ArrivedAfter(p.asOf) {
					out.skipped = append(out.skipped, BulkSkip{id: it.ID, reason: BulkSkipChanged})
				} else {
					targets = append(targets, BulkTarget{id: it.ID})
				}
			}
		}
		slices.SortFunc(targets, func(a, c BulkTarget) int { return strings.Compare(a.id, c.id) })
		slices.SortFunc(out.skipped, func(a, c BulkSkip) int { return strings.Compare(a.id, c.id) })
	}
	var writes []*Filing
	seen := map[string]bool{}
	for _, t := range targets {
		if seen[t.id] {
			continue
		}
		seen[t.id] = true
		it, ok := b.items[t.id]
		switch {
		case !ok:
			out.skipped = append(out.skipped, BulkSkip{id: t.id, reason: BulkSkipMissing})
		case b.filingHoldsIDLocked(t.id):
			// Its optimistic marker may still roll back. Only a committed state can be acknowledged unchanged.
			out.failed = append(out.failed, t.id)
		case p.exact && (t.version != record.VersionOf(it) || p.archiveIDOf[t.id] != it.ArchiveIDForTask(p.todoOf[t.id])):
			out.skipped = append(out.skipped, BulkSkip{id: t.id, reason: BulkSkipChanged})
		case done && !it.Open(), !done && it.Open():
			out.unchanged = append(out.unchanged, t.id)
		case done && t.version != "" && t.version != record.VersionOf(it):
			out.skipped = append(out.skipped, BulkSkip{id: t.id, reason: BulkSkipChanged})
		default:
			w := b.BeginFiling(it, p.now, inboxreconcile.DoneByAction(p.action))
			if done {
				switch p.action {
				case BulkTodo:
					b.fileTodoLocked(it, p.now, p.todoOf[t.id])
				case BulkTask:
					it.Done(p.now, record.DoneByTask)
					b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: p.now.UTC(), By: record.DoneByTask,
						Text: i18n.T(b.UserLang(), "assistant-inbox_chain.linked_task_done"),
						Link: &record.InboxChainLink{Type: record.LinkTodo, ID: p.todoOf[t.id]}})
				default:
					b.File(it, p.now, inboxreconcile.DoneByAction(p.action))
				}
				w.Close()
			} else {
				it.ClearDoneMarker()
			}
			b.SettleFiling(w)
			writes = append(writes, w)
		}
	}
	b.mu.Unlock()

	failed := b.SaveFilings(ctx, writes)

	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range writes {
		it := w.Item()
		if failed[it.ID] {
			out.failed = append(out.failed, it.ID)
		} else {
			out.changed = append(out.changed, it.Listed())
			if done && (p.action == BulkDone || p.action == BulkDismiss) {
				out.settledIDs = append(out.settledIDs, it.ID)
			}
		}
	}
	slices.Sort(out.failed)
	return out
}

// fileTodoLocked files an item as turned into todoID and records it on the chain. The caller holds mu.
func (b *Book) fileTodoLocked(it *record.InboxItem, at time.Time, todoID string) {
	it.Done(at, BulkTodo)
	e := record.InboxChainEntry{Kind: record.ChainDone, At: at.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_todo"), By: BulkTodo}
	if todoID != "" {
		e.Link = &record.InboxChainLink{Type: record.LinkTodo, ID: todoID}
	}
	b.ChainAdd(it, e)
}
