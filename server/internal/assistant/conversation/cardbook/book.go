package cardbook

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedEndedFor is how long an ended approval's ID is remembered: a snapshot read before the owner answered can
// still list its card, and must not put the answered card back (#21671).
const preparedEndedFor = 30 * time.Second

// Book is the active cards. The zero Book is empty and ready.
type Book struct {
	mu            sync.Mutex
	cards         map[string]*Card
	preparedEnded map[string]time.Time
	escalations   escalations
	ownership     uint64 // bumped by every change of who answers for a card's agent
	codex         codexSeen
	screens       screencard.Book
}

func (b *Book) putLocked(c *Card) {
	if b.cards == nil {
		b.cards = map[string]*Card{}
	}
	b.cards[c.ix.ID] = c
}

func (b *Book) isCurrentLocked(c *Card) bool { return c != nil && b.cards[c.ix.ID] == c }

// removeLocked takes c out with its timers. A newer card under the same ID stays.
func (b *Book) removeLocked(c *Card) bool {
	if !b.isCurrentLocked(c) {
		return false
	}
	delete(b.cards, c.ix.ID)
	if c.prepared != nil {
		b.notePreparedEndedLocked(c.ix.ID, time.Now())
	}
	if c.orphaned != nil {
		c.orphaned.Stop()
	}
	c.stopReminderLocked()
	return true
}

func (b *Book) notePreparedEndedLocked(id string, now time.Time) {
	if b.preparedEnded == nil {
		b.preparedEnded = map[string]time.Time{}
	}
	for k, at := range b.preparedEnded {
		if now.Sub(at) >= preparedEndedFor {
			delete(b.preparedEnded, k)
		}
	}
	b.preparedEnded[id] = now
}

// View is a copy of the card pending under id.
func (b *Book) View(id string) (fleetstate.ActiveCardView, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		return fleetstate.ActiveCardView{}, false
	}
	return c.viewLocked(), true
}

// Views are copies of every pending card, taken at one moment, in no order.
func (b *Book) Views() []fleetstate.ActiveCardView {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]fleetstate.ActiveCardView, 0, len(b.cards))
	for _, c := range b.cards {
		out = append(out, c.viewLocked())
	}
	return out
}

// Has reports whether a card is pending under id.
func (b *Book) Has(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cards[id] != nil
}

// IsCurrent reports whether c is still the card pending under its ID.
func (b *Book) IsCurrent(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isCurrentLocked(c)
}

// Interaction is c's card, whether it is pending or ended.
func (b *Book) Interaction(c *Card) proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fleetstate.CloneInteraction(c.ix)
}

// Display is c as the apps show it, while it is still pending.
func (b *Book) Display(c *Card) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isCurrentLocked(c) {
		return proto.Interaction{}, false
	}
	return fleetstate.CloneInteraction(c.displayLocked()), true
}

// ViewsOn are copies of the cards raised on machine, taken at one moment, in no order.
func (b *Book) ViewsOn(machine string) []fleetstate.ActiveCardView {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []fleetstate.ActiveCardView
	for _, c := range b.cards {
		if c.ix.MachineID == machine {
			out = append(out, c.viewLocked())
		}
	}
	return out
}

// PreparedEnded reports whether id was an approval that ended a moment ago, or is one that is ending; live that it is
// one that still waits. A snapshot read before may list it, and must not ask it again.
func (b *Book) PreparedEnded(id string, now time.Time) (ended, live bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		at, was := b.preparedEnded[id]
		return was && now.Sub(at) < preparedEndedFor, false
	}
	return c.prepared != nil && c.prepared.terminal, c.prepared != nil && !c.prepared.terminal
}

// ViewsOf are copies of the cards session raised, on whichever computer.
func (b *Book) ViewsOf(session string) []fleetstate.ActiveCardView {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []fleetstate.ActiveCardView
	for _, c := range b.cards {
		if c.ix.SessionID == session {
			out = append(out, c.viewLocked())
		}
	}
	return out
}
