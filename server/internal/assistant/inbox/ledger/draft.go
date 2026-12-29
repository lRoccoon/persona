package ledger

import (
	"bytes"
	"context"
	"errors"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	// ErrDraftMoved: the item's text changed since the draft was checked against it. Check it again.
	ErrDraftMoved = errors.New("the item changed under the draft")
	// ErrDraftHidden: the item may not be read any more.
	ErrDraftHidden = errors.New("the item may not be read")
	// ErrDraftUngrounded: the draft says what the item does not, and nobody asked to publish it.
	ErrDraftUngrounded = errors.New("the draft is not grounded")
)

// DraftOffer is a reply the model wrote on request: g is its text with the marks of its check against was, a copy of
// the item. A handback asks the conversation to do it, for a text the item does not support.
type DraftOffer struct {
	g        *record.InboxSuggestion
	was      record.InboxItem
	readable bool
	publish  bool
	chain    string
	detail   string
	basis    DraftBasis
}

// DraftBasis is what the draft was written under: the item's state, the policy and whether it covered the item, what
// the user asked for, and the judgement of the result.
type DraftBasis struct {
	state      []byte
	policy     *assistantwire.InboxReplyPolicyConfig
	covered    bool
	instructed bool
	authorized bool
	decision   *record.InboxReplyPolicySnapshot
}

func NewDraftBasis(state []byte, policy *assistantwire.InboxReplyPolicyConfig, covered, instructed, authorized bool, decision *record.InboxReplyPolicySnapshot) DraftBasis {
	return DraftBasis{state: state, policy: policy, covered: covered, instructed: instructed, authorized: authorized, decision: decision}
}

// NewDraftOffer offers g. readable says whether the source may be read at all, publish whether the draft goes on the
// item in any case, and chain and detail what the item's history says about it.
func NewDraftOffer(g *record.InboxSuggestion, was record.InboxItem, basis DraftBasis, readable, publish bool, chain, detail string) DraftOffer {
	return DraftOffer{g: g, was: was, basis: basis, readable: readable, publish: publish, chain: chain, detail: detail}
}

// PublishedDraft is a draft between its two saves. Publication is a two-phase durable change: the first row is
// deliberately pending, and only a separate successful commit makes the model's text confirmable. A restart between
// them therefore retains a fail-closed marker.
type PublishedDraft struct {
	b      *Book
	it     *record.InboxItem
	g      *record.InboxSuggestion
	w      *Write
	failed bool
}

// Version is the suggestion's; 0 when the draft was only handed to the composer.
func (p *PublishedDraft) Version() int {
	if p.g == nil {
		return 0
	}
	return p.g.Version
}

// Pending reports whether Commit is still to be called.
func (p *PublishedDraft) Pending() bool { return p.w != nil }

// OfferDraft takes a draft for the item under the rules as they are now. One no policy covers is handed to the
// composer; the others become the item's suggestion, so a client cannot send them as the user's own words.
func (b *Book) OfferDraft(ctx context.Context, id string, o DraftOffer, now ReplyRules) (*PublishedDraft, error) {
	b.mu.Lock()
	it := b.items[id]
	covers, err := b.draftRefusalLocked(it, o, now)
	if err != nil {
		b.mu.Unlock()
		return nil, err
	}
	if !o.publish && !covers && !o.basis.covered {
		it.HandDraft(o.g.Text, o.g.ToneCard)
		b.mu.Unlock()
		b.Save(ctx, []*record.InboxItem{it})
		return &PublishedDraft{b: b, it: it}, nil
	}
	g, at := o.g, b.core.Now().UTC()
	it.BindDraft(g, at)
	// The decision about the text stays the item's even when the draft is not stored.
	if !g.Handback && covers {
		if inboxsend.IsLegacyReplyPolicyConfig(now.policy) {
			record.SnapshotReplyPolicy(g, it, now.policy)
		} else {
			g.ReplyPolicy = record.CloneReplyPolicySnapshot(o.basis.decision)
			it.ReplyPolicy = record.CloneReplyPolicySnapshot(o.basis.decision)
		}
	}
	if !g.Handback {
		g.ReplyPublicationPending = true
		if it.UncertainReply(g, g.Text, true) != nil {
			// There is no attempt outcome to return. Keep an unresolved physical send on its existing card instead of
			// returning the same text as though it were safe for an old client to send again.
			b.mu.Unlock()
			return nil, record.ErrSuggestionStale
		}
	}
	w := BeginWrite(it)
	it.TakeDraft(g, at)
	e := record.InboxChainEntry{Kind: record.ChainHandling, At: at, Text: o.chain, Detail: o.detail}
	if a := it.Agent; !g.Handback && (a.MachineID != "" || a.SessionID != "") {
		e.Link = &record.InboxChainLink{Type: record.LinkSession, MachineID: a.MachineID, SessionID: a.SessionID}
	}
	b.ChainAdd(it, e)
	if !g.Handback && record.MirroredLegacyReply(it) == nil {
		b.Restore(w)
		b.mu.Unlock()
		return nil, record.ErrSuggestionStale
	}
	b.Settle(w)
	b.mu.Unlock()
	if g.Handback {
		if b.SaveWrites(ctx, []*Write{w}, "its grounded handback suggestion")[id] || w.Undone() {
			return nil, ErrNotPersisted
		}
		return &PublishedDraft{b: b, it: it, g: g}, nil
	}
	failed := b.SaveWrites(ctx, []*Write{w}, "its on-demand reply suggestion")[id]
	return &PublishedDraft{b: b, it: it, g: g, w: w, failed: failed}, nil
}

// draftRefusalLocked is why the draft is not taken; nil when it is, with whether the policy covers the item now. The
// caller holds mu.
func (b *Book) draftRefusalLocked(it *record.InboxItem, o DraftOffer, now ReplyRules) (covers bool, err error) {
	switch {
	case it == nil:
		return false, ErrNoItem
	case !it.SameDraftBasis(&o.was):
		return false, ErrDraftMoved
	case !o.readable || !b.visibilityAllowedLocked(it, now.visibility, nil):
		return false, ErrDraftHidden
	case o.g.Handback && !o.publish:
		return false, ErrDraftUngrounded
	}
	was := o.basis
	covers = record.ReplyPolicyApplies(now.policy, it)
	if !covers && !was.covered && !o.publish {
		return covers, nil
	}
	legacy := covers && inboxsend.IsLegacyReplyPolicyConfig(now.policy)
	switch {
	case !bytes.Equal(was.state, record.StateOf(it)):
		return covers, record.ErrSuggestionStale
	case was.covered && !covers, legacy && was.instructed && !was.authorized:
		return covers, record.ErrReplyPolicyDenied
	}
	if p := record.CompileReplyPolicy(now.policy); covers && !legacy && p.Enabled() &&
		(was.decision == nil || p.AllowsOwnerDraft(was.decision, record.ReplyPolicyContentVersion(it)) != nil) {
		return covers, record.ErrReplyPolicyBlocked
	}
	if !it.Open() {
		return covers, record.ErrItemDone
	}
	if was.covered && !reflect.DeepEqual(was.policy, now.policy) {
		return covers, record.ErrReplyPolicyDenied
	}
	if legacy {
		if err := record.ReplyPolicySuggestionGate(it, record.SuggestReply, now.policy); err != nil {
			return covers, err
		}
	}
	if !o.g.Handback && it.SameReplyAttempt(o.g.Text, nil, false) != nil {
		return covers, record.ErrSuggestionStale
	}
	return covers, nil
}

// currentLocked reports whether the draft still is the item's suggestion, as an old client sees it too.
func (p *PublishedDraft) currentLocked() bool {
	return p.b.isCurrent(p.it) && record.CurrentSuggestion(p.it) == p.g && record.MirroredLegacyReply(p.it) == p.g
}

// Commit makes the pending draft confirmable. When it fails, or something newer took the draft's place, the text must
// not be returned as though it could still be sent.
func (p *PublishedDraft) Commit(ctx context.Context) error {
	b, it, g, w := p.b, p.it, p.g, p.w
	p.w = nil
	b.mu.Lock()
	undone := w.Undone()
	// A concurrent mutation can make the generic rollback unsafe even though this exact draft was never saved. Keep its
	// provenance as a fail-closed tombstone instead of letting a later old-client reply treat the unpublished model text
	// as the user's own.
	tombstone := p.failed && !undone && b.isCurrent(it) && record.CurrentSuggestion(it) == g
	if tombstone {
		g.ReplyPublicationFailed = true
		b.Touched(it.ID)
	}
	current := p.currentLocked() && w.Unchanged()
	b.mu.Unlock()
	if tombstone {
		// The first failed save can be followed by a successful metadata write that still carries the false marker. Persist
		// the tombstone as its own change, without SaveWrites' automatic rollback of the draft it is meant to quarantine.
		b.Save(ctx, []*record.InboxItem{it})
	}
	if p.failed || undone {
		return ErrNotPersisted
	}
	if !current {
		return record.ErrSuggestionStale
	}
	b.mu.Lock()
	if !p.currentLocked() {
		b.mu.Unlock()
		return record.ErrSuggestionStale
	}
	g.ReplyPublicationPending = false
	b.Touched(it.ID)
	committed := record.StateOf(it)
	b.mu.Unlock()
	failed := b.Save(ctx, []*record.InboxItem{it})[it.ID]
	b.mu.Lock()
	defer b.mu.Unlock()
	if failed {
		if record.CurrentSuggestion(it) == g {
			g.ReplyPublicationPending = true
			b.Touched(it.ID)
		}
		return ErrNotPersisted
	}
	// The second save may have persisted a concurrent replacement.
	if !p.currentLocked() || g.ReplyPublicationPending || !bytes.Equal(record.StateOf(it), committed) {
		return record.ErrSuggestionStale
	}
	return nil
}

// DraftableItem is a copy of an open item a reply may be drafted for. With checked false the settings are not known and
// only what the item itself says counts.
func (b *Book) DraftableItem(id string, visibility *assistantwire.InboxVisibilityConfig, checked bool) (record.InboxItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, err := b.draftableLocked(id, visibility, checked)
	if err != nil {
		return record.InboxItem{}, err
	}
	return inboxread.Clone(*it), nil
}

func (b *Book) draftableLocked(id string, visibility *assistantwire.InboxVisibilityConfig, checked bool) (*record.InboxItem, error) {
	it := b.items[id]
	switch {
	case it == nil:
		return nil, ErrNoItem
	case !it.Open():
		return nil, record.ErrItemDone
	case it.VisibilityExcluded || checked && b.VisibilityWithMembersExcludedLocked(it, visibility):
		return nil, record.ErrCannotReply
	}
	return it, nil
}

// DraftAgentStarted records the conversation h that drafts a reply to the item, with e on its history. An item that
// needs no reply any more refuses it: the conversation is to be stopped. There is no rollback, for the conversation runs.
func (b *Book) DraftAgentStarted(ctx context.Context, id string, visibility *assistantwire.InboxVisibilityConfig, checked bool, h assistantwire.InboxHandoff, e record.InboxChainEntry) (record.InboxItem, error) {
	b.mu.Lock()
	it, err := b.draftableLocked(id, visibility, checked)
	if err != nil {
		b.mu.Unlock()
		return record.InboxItem{}, err
	}
	it.Handoffs = inboxreconcile.AppendHandoff(it.Handoffs, h, HandoffsMax)
	b.ChainAdd(it, e)
	out := it.Listed()
	b.mu.Unlock()
	if b.Save(ctx, []*record.InboxItem{it})[id] {
		b.core.Logf("inbox: %s draft agent %s started but could not be saved; the live state stays until the next save", id, textfmt.Short(h.SessionID))
	}
	return out, nil
}
