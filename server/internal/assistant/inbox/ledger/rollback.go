package ledger

import (
	"bytes"
	"encoding/json"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A write whose row failed must not leave memory ahead of the database (#4366): a restart would read the old row,
// and until then the apps and the AI twin would act on a state that was never kept. Write snapshots an item
// before a change and, when its row could not be written, gives it back exactly what the row still holds, but only
// while nothing else moved the item since the change (its stored form and its mutation stamp are still the ones the
// change left). A concurrent move wins: its own save writes the row.

// Write is one item's change on its way to the database.
type Write struct {
	it         *record.InboxItem
	review     *assistantwire.InboxExternalReview
	superseded bool
	open, held bool
	prev       []byte // the item's stored form before the change; nil for an item the change created
	told       int    // the agent's in-memory note count before the change
	applied    []byte // the stored form the change left (settle); nil while a round's step is changing it (RoundWrite)
	gen        uint64 // the mutation stamp settle took
	undone     bool   // its row failed and the change was undone (UndoWrites)
	saved      func() // what its flow notes of the change, run only once the row is written (WhenSaved)
}

// BeginWrite snapshots an item before a change; NewWrite stands for an item the change creates. Under b.mu.
func BeginWrite(it *record.InboxItem) *Write {
	w := &Write{it: it, review: it.ExternalReview, prev: record.StateOf(it), open: it.Open(), held: it.ConversationRunning()}
	if it.Agent != nil {
		w.told = it.Agent.NotesTold()
	}
	return w
}

func NewWrite(it *record.InboxItem) *Write { return &Write{it: it} }

// Item is the changed item.
func (w *Write) Item() *record.InboxItem { return w.it }

// WhenSaved has note run once the row is written, under b.mu.
func (w *Write) WhenSaved(note func()) { w.saved = note }

// Undone says that the row could not be written and the change was undone.
func (w *Write) Undone() bool { return w.undone }

// Superseded says that the row was not replaced because another writer had changed it.
func (w *Write) Superseded() bool { return w.superseded }

// underReview says that the item was under an outside review when the change began.
func (w *Write) underReview() bool { return w.review != nil }

// Unchanged says that the item's stored form is still the one the change left. Under b.mu.
func (w *Write) Unchanged() bool { return bytes.Equal(record.StateOf(w.it), w.applied) }

func ItemsOf(ws []*Write) []*record.InboxItem {
	out := make([]*record.InboxItem, len(ws))
	for i, w := range ws {
		out[i] = w.it
	}
	return out
}

// settle records what the change left and stamps the item. Under b.mu, right after the change.
func (b *Book) Settle(w *Write) {
	if !w.open && w.it.DoneAt == nil && b.filing[w.it.ID] == nil {
		b.cardFiling.ObservePrevJSON(w.it.ID, w.prev)
	}
	if it := w.it; w.open && !it.Open() && it.Agent != nil && b.filing[it.ID] == nil {
		if b.closing.Decision(it) == nil {
			it.RetireTurn(false)
		}
		// Some source paths clear handling before setting DoneAt.
		b.closing.Begin(it, w.held)
	}
	w.applied = record.StateOf(w.it)
	w.gen = b.Touched(w.it.ID)
}

// holds says the item is still the one this change left. Under b.mu.
func (b *Book) Holds(w *Write) bool {
	return b.holdsState(w.it, w.gen, w.applied)
}

// restore gives the item back what it held before the change; an item the change created is forgotten. Pointers whose value did not change are kept, as are the agent and handling records
// themselves (copied into), so code holding them (deliverNotes compares it.Agent) still finds them. Under b.mu.
func (b *Book) Restore(w *Write) {
	if w.prev == nil {
		b.unpublish(w.it.ID)
		return
	}
	var p record.InboxItem
	if err := json.Unmarshal(w.prev, &p); err != nil {
		return
	}
	cur, agent, handling := w.it, w.it.Agent, w.it.Handling
	cur.Timing().Unobserved(p.Last) // The JSON rollback cannot restore observed intervals.
	if cur.Last != p.Last {
		// An Inbox version whose transaction failed cannot leave a receipt
		// behind for a later, unrelated save.
		cur.RouteChecked(nil)
	}
	cv, pv := reflect.ValueOf(cur).Elem(), reflect.ValueOf(&p).Elem()
	for i := range cv.NumField() {
		switch name := cv.Type().Field(i).Name; name {
		case "ArrivedOf", "ArrivedAt": // the save's own stamp, not the change's
		case "SuggestionAttempts":
			cur.SuggestionAttempts = restoreSuggestionAttempts(p.SuggestionAttempts, cur.SuggestionAttempts)
		default:
			// Unexported runtime state is absent from the JSON snapshot and cannot be interfaced.
			if cv.Type().Field(i).PkgPath != "" {
				continue
			}
			if !reflect.DeepEqual(cv.Field(i).Interface(), pv.Field(i).Interface()) {
				cv.Field(i).Set(pv.Field(i))
			}
		}
	}
	if agent != nil && p.Agent != nil {
		*agent = *p.Agent
		cur.Agent = agent
	}
	if cur.Agent != nil {
		cur.Agent.UndoNotesTold(w.told)
	}
	if handling != nil && p.Handling != nil {
		*handling = *p.Handling
		cur.Handling = handling
	}
}

// UndoWrites is SaveUndo's undo of writes: each one whose row failed is restored while it still holds what its change
// left; what names the change in the log.
func (b *Book) UndoWrites(ws []*Write, what string) func(failed map[string]bool) {
	return func(failed map[string]bool) {
		for _, w := range ws {
			if failed[w.it.ID] && b.Holds(w) {
				b.Restore(w)
				w.undone = true
				b.core.Logf("inbox: %s: %s could not be saved; it is undone and comes again on the next pass", w.it.ID, what)
			} else if w.saved != nil && !failed[w.it.ID] && b.isCurrent(w.it) { // its row was written
				w.saved()
			}
		}
	}
}

// Metadata rollback must not replace an unchanged active reservation with a decoded pointer: the in-flight
// sender still holds that pointer, and the process-local active bit is deliberately absent from stored JSON.
func restoreSuggestionAttempts(previous, current []*record.InboxSuggestionAttempt) []*record.InboxSuggestionAttempt {
	return inboxreconcile.RestoreMatchingEntries(previous, current, func(v *record.InboxSuggestionAttempt) bool { return v == nil },
		(*record.InboxSuggestionAttempt).SameStored)
}
