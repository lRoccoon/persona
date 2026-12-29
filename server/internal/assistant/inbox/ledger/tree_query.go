package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The parent tree read: the node itself, its ancestor chain (nearest first) and the children hanging directly under
// it. It returns listed copies and value parents; the root applies visibility and projects them.

// TreeUp is one ancestor: an item copy when the chain ends on an item, nil when it ends on a todo, session or agent.
type TreeUp struct {
	parent record.InboxParent
	item   *record.InboxItem
}

// Parent is the ancestor reference.
func (u TreeUp) Parent() record.InboxParent { return u.parent }

// Item is the ancestor item copy, or nil for a non-item end.
func (u TreeUp) Item() *record.InboxItem { return u.item }

// Tree is one node's line.
type Tree struct {
	node      record.InboxParent
	item      *record.InboxItem
	ancestors []TreeUp
	children  []record.InboxItem
}

// Node is the requested parent reference.
func (t Tree) Node() record.InboxParent { return t.node }

// Item is the node item when the node is an inbox item.
func (t Tree) Item() *record.InboxItem { return t.item }

// Ancestors are nearest first.
func (t Tree) Ancestors() []TreeUp { return t.ancestors }

// Children are the direct child items, oldest first.
func (t Tree) Children() []record.InboxItem { return t.children }

// NewTreeUp builds an ancestor entry from its parent reference and optional item copy.
func NewTreeUp(parent record.InboxParent, item *record.InboxItem) TreeUp {
	return TreeUp{parent: parent, item: item}
}

// FilterTree applies the visibility boundary to a built tree under one lock. A nil target means the node is a
// non-item reference (todo/session/agent) and is itself visible. Ancestors without an item are chain ends and stay.
// It returns whether the target is visible and the kept children and ancestors.
func (b *Book) FilterTree(target *record.InboxItem, children []record.InboxItem, ancestors []TreeUp,
	cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (bool, []record.InboxItem, []TreeUp) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if target != nil && !b.visibilityAllowedLocked(target, cfg, allowed) {
		return false, nil, nil
	}
	keptChildren := make([]record.InboxItem, 0, len(children))
	for i := range children {
		if b.visibilityAllowedLocked(&children[i], cfg, allowed) {
			keptChildren = append(keptChildren, children[i])
		}
	}
	keptAncestors := make([]TreeUp, 0, len(ancestors))
	for _, up := range ancestors {
		if up.item == nil || b.visibilityAllowedLocked(up.item, cfg, allowed) {
			keptAncestors = append(keptAncestors, up)
		}
	}
	return true, keptChildren, keptAncestors
}

// Tree builds the tree for kind/id. A missing inbox item is ErrNoItem.
func (b *Book) Tree(kind, id string) (Tree, error) {
	if err := CheckParentRef(kind, id); err != nil {
		return Tree{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t := Tree{node: record.InboxParent{Kind: kind, ID: id}, ancestors: []TreeUp{}, children: []record.InboxItem{}}
	if kind == ParentInbox {
		it, ok := b.items[id]
		if !ok {
			return Tree{}, ErrNoItem
		}
		c := it.Listed()
		t.item = &c
		for p, n := it.Parent, 0; p != nil && n < MaxParentDepth+1; n++ {
			up := TreeUp{parent: *p}
			var next *record.InboxParent
			if p.Kind == ParentInbox {
				if x, ok := b.items[p.ID]; ok && x.ID != id {
					xc := x.Listed()
					up.item, next = &xc, x.Parent
				}
			}
			t.ancestors = append(t.ancestors, up)
			p = next
		}
	}
	b.Each(func(x *record.InboxItem) {
		if x.Parent != nil && x.Parent.Kind == kind && x.Parent.ID == id && x.ID != id {
			t.children = append(t.children, x.Listed())
		}
	})
	inboxcontext.SortTreeChildren(t.children, func(it record.InboxItem) time.Time { return it.StartedAt }, func(it record.InboxItem) string { return it.ID })
	return t, nil
}
