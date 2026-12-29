package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The user's merge and undo: the checks, the staged change, the one-transaction save and the per-row rollback all run
// here. The root supplies the visibility snapshot it read and turns the result into the route's reply and wording.

// Skip reasons for a merge or bulk request.
const (
	SkipMissing = "missing" // no such item (forgotten, or never there)
	SkipChanged = "changed" // the item moved since the list the user acted on
)

// ErrMergeNone says fewer than two targets were mergeable.
var ErrMergeNone = errors.New("nothing to merge")

// ErrMergeFailed says the merge's transaction could not be stored and was rolled back.
var ErrMergeFailed = errors.New("merge failed")

// MergeTarget is one requested row with the version the list carried; an empty version skips the version check.
type MergeTarget struct {
	id      string
	version string
}

// NewMergeTarget builds one requested row.
func NewMergeTarget(id, version string) MergeTarget { return MergeTarget{id: id, version: version} }

// ID is the requested row.
func (t MergeTarget) ID() string { return t.id }

// Version is the list's version; empty skips the check.
func (t MergeTarget) Version() string { return t.version }

// MergeSkip names a target left out and why.
type MergeSkip struct {
	id     string
	reason string
}

// ID is the skipped target.
func (s MergeSkip) ID() string { return s.id }

// Reason is SkipMissing or SkipChanged.
func (s MergeSkip) Reason() string { return s.reason }

// MergeResult is what a merge did.
type MergeResult struct {
	item    record.InboxItem
	members []string
	skipped []MergeSkip
	undoID  string
}

// Item is the surviving row as listed.
func (r MergeResult) Item() record.InboxItem { return r.item }

// Members are the merged rows' ids.
func (r MergeResult) Members() []string { return r.members }

// Skipped are the targets left out.
func (r MergeResult) Skipped() []MergeSkip { return r.skipped }

// UndoID is the merge's undo write id.
func (r MergeResult) UndoID() string { return r.undoID }

// MergeBatch merges the mergeable targets in one save transaction. visCfg/allowed are the visibility snapshot the root
// read; extVis says it came from an extension request (missing vs changed skip reasons follow the route's existing
// distinction). The save lock is taken before any member changes and released by the save.
func (b *Book) MergeBatch(ctx context.Context, targets []MergeTarget, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, extVis bool, now time.Time) (MergeResult, error) {
	out := MergeResult{members: []string{}, skipped: []MergeSkip{}}
	b.HoldSaves()
	b.mu.Lock()
	var items []*record.InboxItem
	seen := map[string]bool{}
	for _, t := range targets {
		id, version := t.id, t.version
		if seen[id] {
			continue
		}
		seen[id] = true
		it, ok := b.items[id]
		switch {
		case !ok:
			out.skipped = append(out.skipped, MergeSkip{id: id, reason: SkipMissing})
		case extVis && !b.visibilityWithMembersAllowedLocked(it, visCfg, allowed):
			out.skipped = append(out.skipped, MergeSkip{id: id, reason: SkipMissing})
		case !extVis && b.VisibilityWithMembersExcludedLocked(it, visCfg):
			out.skipped = append(out.skipped, MergeSkip{id: id, reason: SkipChanged})
		case !it.Open() || it.MergedInto != "" || b.filingHoldsIDLocked(id):
			out.skipped = append(out.skipped, MergeSkip{id: id, reason: SkipChanged})
		case version != "" && version != record.VersionOf(it):
			out.skipped = append(out.skipped, MergeSkip{id: id, reason: SkipChanged})
		default:
			items = append(items, it)
		}
	}
	if len(items) < 2 {
		b.mu.Unlock()
		b.ReleaseSaves()
		return out, ErrMergeNone
	}
	sv, took, changed, before, applied, gens := b.stageMergeLocked(items, now)
	b.mu.Unlock()
	failed := b.saveMerged(ctx, changed, before, func(failed map[string]bool) {
		if len(failed) != 0 {
			b.rollbackMergeLocked(changed, before, applied, gens)
		}
	}) // and lets the saves go
	if len(failed) > 0 {
		return out, ErrMergeFailed
	}
	out.item = b.SnapshotListedOf(sv)
	for _, m := range took {
		out.members = append(out.members, m.ID)
	}
	out.undoID = sv.ID
	return out, nil
}

// UnmergeBatch splits the survivor id back into its members and stores the rows. A failed save is not rolled back:
// that is the existing behavior (the rows stay split in memory and the next save or restart reconciles them).
func (b *Book) UnmergeBatch(ctx context.Context, id string, now time.Time) ([]record.InboxItem, error) {
	b.mu.Lock()
	sv := b.items[id]
	if sv == nil || len(sv.MergedFrom) == 0 {
		b.mu.Unlock()
		return nil, ErrNoItem
	}
	changed := b.Unmerge(sv, now)
	b.ForgetListed(changed)
	b.mu.Unlock()
	b.Save(ctx, changed)
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]record.InboxItem, 0, len(changed))
	for _, it := range changed {
		out = append(out, it.Listed())
	}
	return out, nil
}
