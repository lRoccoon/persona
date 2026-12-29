package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Filing is one request to file or reopen an item, from its mark on the item to the row.
//
// Filing exposes its done marker while saves queue, so concurrent filing/reopening requests retain their order.
// Closing handling is staged separately: neither a delivery pass nor another save may see its stop note until the
// row commits. A failed row therefore never changes the live suggestion, draft, pending notes or delivery count.
type Filing struct {
	it            *record.InboxItem
	previous      doneState
	applied       doneState
	close         bool
	held          bool
	last          string
	now           time.Time
	why           string
	staged        []byte
	beforeClosure []byte
	agent         *record.InboxAgent
	handling      *assistantwire.InboxHandling
	suggestion    *record.InboxSuggestion
	told          int
	reopened      *record.InboxItem
	// A request can replace another request's optimistic marker while that row is still being written. If both
	// fail, rollback must reach the state before either request, rather than restoring the first failed marker.
	previousWrite *Filing
	settled       bool
	prepared      bool
	failed        bool
	closed        bool
}

type doneState struct {
	DoneAt   *time.Time
	DoneBy   string
	chain    []record.InboxChainEntry
	chainSeq int
	review   *assistantwire.InboxExternalReview
	gen      uint64
	handling *assistantwire.InboxHandling
}

// Item is the item it files or reopens.
func (w *Filing) Item() *record.InboxItem { return w.it }

// Close has the filing also end the item's conversation, once the row is stored.
func (w *Filing) Close() { w.close = true }

func doneStateOf(it *record.InboxItem) doneState {
	return doneState{it.DoneAt, it.DoneBy, slices.Clone(it.Chain), it.ChainSeq, it.ExternalReview, it.ExternalReviewGen, it.Handling}
}

func (b *Book) BeginFiling(it *record.InboxItem, now time.Time, why string) *Filing {
	w := &Filing{it: it, previous: doneStateOf(it), last: it.Last, held: it.ConversationRunning(), now: now, why: why,
		beforeClosure: closureState(it), agent: it.Agent, handling: it.Handling, suggestion: it.Suggestion}
	if it.Agent != nil {
		w.told = it.Agent.NotesTold()
	}
	if pending := b.filing[it.ID]; pending != nil && b.holdsFiling(pending) {
		w.previousWrite = pending
	} else {
		b.observeCardFiling(it)
	}
	return w
}

func (b *Book) SettleFiling(w *Filing) {
	if w.close && w.agent != nil {
		b.closing.Begin(w.it, w.held)
	}
	if w.previous.DoneAt != nil && w.it.DoneAt == nil && w.it.ExternalReviewGen == w.previous.gen {
		w.it.InvalidateExternalReview()
	}
	w.applied = doneStateOf(w.it)
	b.Touched(w.it.ID)
	b.filing[w.it.ID] = w
}

func (b *Book) holdsFiling(w *Filing) bool {
	it := w.it
	return b.items[it.ID] == it && b.filing[it.ID] == w && it.DoneAt == w.applied.DoneAt && it.DoneBy == w.applied.DoneBy
}

// filingHoldsIDLocked reports whether a pending filing's optimistic mark still owns the item. The caller holds mu.
func (b *Book) filingHoldsIDLocked(id string) bool {
	w := b.filing[id]
	return w != nil && b.holdsFiling(w)
}

// filingSnapshot removes optimistic changes belonging to other pending requests. An unrelated save (such as a
// delivery acknowledgement) must not make a filing durable before that request reaches its own write. A filing
// writes its own marker/chain, leaving later requests queued; a newer committed request supersedes older ones.
func (b *Book) filingSnapshot(it *record.InboxItem, target *Filing) (*record.InboxItem, bool) {
	latest := b.filing[it.ID]
	if latest == nil || !b.holdsFiling(latest) {
		return it, false
	}
	c := *it
	for w := latest; w != nil; w = w.previousWrite {
		if w == target {
			for p := w.previousWrite; p != nil && (!p.settled || p.failed); p = p.previousWrite {
				restoreFiling(&c, p, false)
			}
			return &c, true
		}
		if w.settled && !w.failed {
			break
		}
		restoreFiling(&c, w, true)
	}
	return &c, false
}

// closureState excludes unrelated fields: a concurrent title or parent edit must not prevent a committed closure.
func closureState(it *record.InboxItem) []byte {
	agent := it.Agent
	if agent != nil {
		a := *agent
		// An in-flight delivery may trim notes, reset recovery attempts, and finish a wake while this row is out.
		// Its own save follows ours; it must not prevent closure or clear the newly committed stop note. New notes are detected by told.
		a.Pending, a.Wake, a.StartedAt, a.RecoveryAttempts, a.TurnRetries = nil, false, nil, 0, 0
		agent = &a
	}
	raw, _ := json.Marshal(struct {
		Agent      *record.InboxAgent
		Handling   *assistantwire.InboxHandling
		Suggestion *record.InboxSuggestion
	}{agent, it.Handling, it.Suggestion})
	return raw
}

// prepareClosing detaches every record CloseHandling mutates. The nested draft/notes are only read or detached by
// CloseHandling, so their existing aliases remain intact on the live item. Under mu.
func (b *Book) prepareClosing(w *Filing) *record.InboxItem {
	it := w.it
	row, prepared := b.filingSnapshot(it, w)
	w.prepared = prepared
	if prepared && !w.close && w.previous.DoneAt != nil && w.previousWrite == nil && w.sameHandling(w.beforeClosure) {
		// A failed reopen must not consume the closure note or invalidate a live turn.
		c := *row
		c.DetachTurn()
		c.RetireTurn(true)
		w.staged = w.beforeClosure
		w.reopened = &c
		return &c
	}
	if !w.close || !prepared {
		return row
	}
	if w.previousWrite != nil && w.previousWrite.closed && !it.Handled() {
		w.closed = true
		return row // its earlier committed closure is already queued; keep that note for delivery
	}
	if !w.sameHandling(w.beforeClosure) {
		return row // handling changed while this filing was waiting for its save turn
	}
	w.staged = w.beforeClosure
	c := *row
	c.DetachTurn()
	b.CloseHandling(&c, w.why, w.now)
	return &c
}

func (w *Filing) sameHandling(state []byte) bool {
	return w.it.Last == w.last && w.it.Agent == w.agent && w.it.Handling == w.handling && w.it.Suggestion == w.suggestion &&
		(w.agent == nil || w.agent.NotesTold() == w.told) && bytes.Equal(closureState(w.it), state)
}

// restoreFiling restores only this filing's done/chain edits. Keep entries and edits that arrived while storage was
// out, including a newer chain sequence; reconstruct a capped chain from the previous entries and those kept now.
func restoreFiling(it *record.InboxItem, w *Filing, owned bool) {
	prior := w
	for prior.previousWrite != nil && prior.previousWrite.failed {
		prior = prior.previousWrite
	}
	prev := prior.previous
	// An intervening successful request can separate failed writers. Its captured previous chain still contains
	// those older optimistic entries, so normalize it before restoring it; otherwise rollback resurrects them.
	chain := record.InboxItem{Chain: prev.chain, ChainSeq: prev.chainSeq}
	for p := prior.previousWrite; p != nil; p = p.previousWrite {
		if p.failed {
			restoreFilingChain(&chain, p, p.previous)
		}
	}
	prev.chain, prev.chainSeq = chain.Chain, chain.ChainSeq
	if owned {
		it.DoneAt, it.DoneBy = prev.DoneAt, prev.DoneBy
		if it.Last == w.last && it.ExternalReviewGen == w.applied.gen {
			it.ExternalReview, it.ExternalReviewGen = prev.review, prev.gen
			if prev.review != nil && it.Handling == nil {
				it.Handling = prev.handling
			}
		}
	}
	restoreFilingChain(it, w, prev)
}

func restoreFilingChain(it *record.InboxItem, w *Filing, prev doneState) {
	it.Chain = inboxreconcile.RestoreChain(prev.chain, w.applied.chain, it.Chain, record.ChainMax, func(e record.InboxChainEntry) string { return e.ID })
	if it.ChainSeq == w.applied.chainSeq {
		it.ChainSeq = prev.chainSeq
	}
}

// SaveFilings stores filings already settled, in the order they were asked for, and takes back what failed. Each
// conversation that was told to stop gets its note once the row is stored.
func (b *Book) SaveFilings(ctx context.Context, ws []*Filing) map[string]bool {
	items := make([]*record.InboxItem, 0, len(ws))
	byID := make(map[string]*Filing, len(ws))
	for _, w := range ws {
		items = append(items, w.it)
		byID[w.it.ID] = w
	}
	var tell []*record.InboxItem
	failed := b.SavePrepared(ctx, items, func(it *record.InboxItem) *record.InboxItem {
		return b.prepareClosing(byID[it.ID])
	}, func(failed map[string]bool) {
		for _, w := range ws {
			pending := false
			for p := b.filing[w.it.ID]; p != nil && (!p.settled || p.failed); p = p.previousWrite {
				if p == w {
					pending = true
					break
				}
			}
			w.settled, w.failed = true, failed[w.it.ID]
			owned := b.holdsFiling(w)
			if b.filing[w.it.ID] == w {
				delete(b.filing, w.it.ID)
			}
			if b.items[w.it.ID] != w.it {
				continue
			}
			if failed[w.it.ID] {
				// A newer filing owns the done marker, but must not keep the failed request's chain entries.
				if pending {
					restoreFiling(w.it, w, owned)
					if owned {
						// Saves can reach storage out of mutation order. Rolling back the latest writer restores an
						// older pending marker; keep its ownership so filters and later saves still see that chain.
						for p := w.previousWrite; p != nil; p = p.previousWrite {
							if p.failed {
								continue
							}
							if !p.settled && w.it.DoneAt == p.applied.DoneAt && w.it.DoneBy == p.applied.DoneBy {
								b.filing[w.it.ID] = p
							}
							break
						}
					}
				}
			} else if w.prepared {
				if w.close {
					b.closing.Filed(w.it, w.applied.DoneAt)
				}
				for p := w.previousWrite; p != nil && (!p.settled || p.failed); p = p.previousWrite {
					restoreFiling(w.it, p, false)
				}
			}
			if !w.failed && w.prepared && w.staged != nil && w.sameHandling(w.staged) {
				// Publish only committed changes to the same handling. A queued filing owns the done marker,
				// but its rollback cannot restore the turn saved by a reopen still in its chain.
				if c := w.reopened; c != nil {
					if latest := b.filing[w.it.ID]; owned || pending && latest != nil && b.holdsFiling(latest) {
						w.it.Agent, w.it.Handling, w.it.Suggestion = c.Agent, c.Handling, c.Suggestion
					}
					continue
				}
				if b.CloseHandling(w.it, w.why, w.now) {
					tell = append(tell, w.it)
				}
				w.closed = true
			}
		}
	})
	for _, it := range tell {
		go func() {
			b.lockAfterClosure(it)
			b.mu.Unlock()
			b.after.Deliver(context.WithoutCancel(ctx), it)
		}()
	}
	return failed
}

// CloseHandling: the event is over (the user filed it, replied elsewhere…): its suggestion goes, and a conversation
// still on it (or with a suggestion out) is told to stop; why is how (prompts/inbox/handling/closed.md). It says
// whether there is something to tell. Under b.mu.
func (b *Book) CloseHandling(it *record.InboxItem, why string, now time.Time) bool {
	if it.Suggestion != nil && it.Suggestion.AutoStartAt != nil {
		it.Suggestion.AutoStartAt = nil
	}
	a := it.Agent
	if a == nil {
		return false
	}
	active := it.Handling != nil && it.Handled() && !(it.Suggestion != nil && it.Suggestion.Kind == record.SuggestConclusion && it.Handling.State == record.HandlingDone)
	if b.items[it.ID] == it {
		if b.closing.Decision(it) == nil && !it.Open() {
			// Reconstruct only the pre-close fields used for admission.
			prev := record.InboxItem{Agent: a, Handling: it.Handling}
			b.closing.Begin(it, prev.ConversationRunning())
		}
		var am, as, lm, ls string
		if a.AutoAgentNotify != nil {
			am, as = a.AutoAgentNotify.MachineID, a.AutoAgentNotify.SessionID
		}
		if latest := it.LatestAgentLink(); latest != nil {
			lm, ls = latest.MachineID, latest.SessionID
		}
		if t, ok := inboxautoagent.ExtractCloseHardBrakeTarget(it.ID, why, a.MachineID, a.SessionID,
			a.AutoAgentNotify != nil, a.AutoAgentNotify != nil && a.AutoAgentNotify.AgentStopped,
			am, as, it.Handling != nil && it.Handling.State == record.HandlingAgent, lm, ls); ok {
			b.closing.Stage(it, t)
		}
	}
	if it.Handling == nil {
		it.RetireTurn(false)
		return false
	}
	it.Suggestion = nil
	record.ClearClosedAgent(a)
	it.SetHandling(record.HandlingDone, "", now)
	if !active || a.SessionID == "" {
		return false
	}
	a.QueueClosed(why)
	return true
}

// lockAfterClosure takes b.mu once no write that ends the item's conversation is under way.
func (b *Book) lockAfterClosure(it *record.InboxItem) {
	b.mu.Lock()
	// A failed filing or merge still owns the conversation. Wait without the book lock.
	for b.items[it.ID] == it {
		done := b.closing.Decision(it)
		if done == nil {
			break
		}
		b.mu.Unlock()
		<-done
		b.mu.Lock()
	}
}

// StageDone applies a single-item done/dismiss/reopen filing transition under b.mu.
func (b *Book) StageDone(id string, done, dismiss bool, now time.Time) (*Filing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, ErrNoItem
	}
	w := b.BeginFiling(it, now, inboxreconcile.DoneByOf(dismiss))
	if done {
		if it.Open() {
			b.File(it, w.now, w.why)
			w.close = true
		} else if w.previousWrite != nil && w.previousWrite.close {
			// Another filing is uncommitted: take over its closure with our own chain entry.
			b.File(it, w.now, w.why)
			w.close = true
		} else {
			it.Done(w.now, w.why)
		}
	} else {
		it.DoneAt, it.DoneBy = nil, ""
	}
	b.SettleFiling(w)
	return w, nil
}
