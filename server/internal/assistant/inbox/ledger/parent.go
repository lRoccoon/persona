package ledger

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/i18n"
)

// An item's parent: another item, a todo, an Agent session or a personal Agent session. The user's move validates the
// reference, keeps the tree acyclic and restores the previous parent when the write fails and nothing moved meanwhile.

// Parent kinds.
const (
	ParentInbox   = "inbox"
	ParentSession = "session"
	ParentAgent   = "agent"
)

// Who set a parent.
const (
	ParentByContinues = "continues"
	ParentByConnector = "connector"
	ParentByUser      = "user"
)

// MaxParentDepth is how many parents up an item may sit.
const MaxParentDepth = 8

var (
	ErrParentKind  = i18n.ErrEnglish("inbox-errors.parent_kind")
	ErrParentID    = i18n.ErrEnglish("inbox-errors.parent_id")
	ErrParentCycle = i18n.ErrEnglish("inbox-errors.parent_cycle")
	ErrParentDeep  = i18n.ErrEnglish("inbox-errors.parent_deep")
)

// ParentWrite is one optimistic parent update with its rollback handle and the listed snapshot.
type ParentWrite struct {
	it         *record.InboxItem
	prev, next *record.InboxParent
	gen        uint64
}

// Item is the changed item.
func (w *ParentWrite) Item() *record.InboxItem { return w.it }

// CheckParentRef validates a parent reference's kind and id.
func CheckParentRef(kind, id string) error {
	return inboxcontext.CheckParentRef(kind, id, ErrParentKind, ErrParentID)
}

// ParentFits reports whether item id may hang under parent: not itself or one of its descendants, with ancestors within
// the depth limit. The caller holds mu.
func (b *Book) ParentFits(id, parent string) error {
	return inboxcontext.CheckParentFits(id, parent, MaxParentDepth, func(cur string) (string, string, bool) {
		if up := b.items[cur]; up != nil && up.Parent != nil {
			return up.Parent.Kind, up.Parent.ID, true
		}
		return "", "", false
	}, ErrParentCycle, ErrParentDeep)
}

// stageParent validates and applies a user parent update under mu, returning the rollback handle and listed snapshot.
func (b *Book) stageParent(id string, p *record.InboxParent) (*ParentWrite, record.InboxItem, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, record.InboxItem{}, http.StatusNotFound, ErrNoItem
	}
	if p != nil {
		if err := CheckParentRef(p.Kind, p.ID); err != nil {
			return nil, record.InboxItem{}, http.StatusBadRequest, err
		}
		if p.Kind == ParentInbox {
			if _, ok := b.items[p.ID]; !ok {
				return nil, record.InboxItem{}, http.StatusNotFound, ErrNoItem
			}
			if err := b.ParentFits(id, p.ID); err != nil {
				return nil, record.InboxItem{}, http.StatusConflict, err
			}
		}
		p = &record.InboxParent{Kind: p.Kind, ID: p.ID, By: ParentByUser}
	}
	prev := it.Parent
	it.Parent = p
	gen := b.Touched(id)
	return &ParentWrite{it: it, prev: prev, next: p, gen: gen}, it.Listed(), http.StatusOK, nil
}

// rollbackParentLocked restores the previous parent after a failed write, unless something moved the item since. The
// caller holds mu.
func (b *Book) rollbackParentLocked(w *ParentWrite) {
	if b.sameMark(w.it, w.gen) && w.it.Parent == w.next {
		w.it.Parent = w.prev
	}
}

// SetParent is the user's PUT: stage, save and roll back on failure. It returns the listed item and an HTTP status.
func (b *Book) SetParent(ctx context.Context, id string, p *record.InboxParent) (record.InboxItem, int, error) {
	w, out, code, err := b.stageParent(id, p)
	if err != nil {
		return record.InboxItem{}, code, err
	}
	failed := b.SaveUndo(ctx, []*record.InboxItem{w.it}, func(failed map[string]bool) {
		if failed[id] {
			b.rollbackParentLocked(w)
		}
	})
	if failed[id] {
		return record.InboxItem{}, http.StatusInternalServerError, ErrNotPersisted
	}
	return out, http.StatusOK, nil
}

// OfferParent gives it p unless what it has outranks p. An inbox parent that would cycle or sit too deep is dropped.
// The caller holds mu.
func (b *Book) OfferParent(it *record.InboxItem, p *record.InboxParent) {
	if p == nil {
		return
	}
	if cur := it.Parent; cur != nil && (cur.By == ParentByUser || cur.By == ParentByConnector && p.By == ParentByContinues) {
		return
	}
	if p.Kind == ParentInbox && b.ParentFits(it.ID, p.ID) != nil {
		return
	}
	it.Parent = p
	if p.Kind == ParentInbox {
		record.Relate(it, b.items[p.ID])
	}
}
