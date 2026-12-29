package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReminderState is how far card ID's one follow-up reminder is, as a manager hands it to the next.
type ReminderState struct {
	sent bool
	at   time.Time
}

// NewReminderState is a reminder that was sent, or is due at at.
func NewReminderState(sent bool, at time.Time) ReminderState {
	return ReminderState{sent: sent, at: at}
}

func (s ReminderState) Sent() bool     { return s.sent }
func (s ReminderState) Due() time.Time { return s.at }

// Reminders is when follow-ups are sent and by whom. Kept is what the manager before this one left for a card, used up
// by reading it; it must not call Book. Armed is false while this manager may not act yet: the time is kept, no timer
// runs.
type Reminders struct {
	delay time.Duration
	armed bool
	kept  func(id string, now time.Time) (ReminderState, bool)
	fire  func(c *Card)
}

// NewReminders sends a follow-up delay after a card was pushed.
func NewReminders(delay time.Duration, armed bool, kept func(id string, now time.Time) (ReminderState, bool), fire func(c *Card)) Reminders {
	return Reminders{delay: delay, armed: armed, kept: kept, fire: fire}
}

func outlives(ix proto.Interaction, at time.Time) bool {
	return !ix.NoExpiry && !ix.ExpiresAt.IsZero() && !at.Before(ix.ExpiresAt)
}

func (c *Card) armReminderLocked(r Reminders, in time.Duration) {
	c.remindTimer = time.AfterFunc(max(in, 0), func() { r.fire(c) })
}

// Remind plans the one follow-up of ix, once it was pushed and while nobody answered it.
func (b *Book) Remind(ix proto.Interaction, r Reminders, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || c.claimed || c.graceEnded || !c.told || !c.pushed || c.reminded || c.remindTimer != nil {
		return
	}
	at := now.Add(r.delay)
	if kept, ok := r.kept(ix.ID, now); ok {
		if kept.sent {
			c.reminded, c.remindAt = true, time.Time{}
			return
		}
		if !kept.at.IsZero() {
			if outlives(ix, kept.at) {
				return
			}
			at = now.Add(max(kept.at.Sub(now), 0))
		}
	} else if outlives(ix, at) {
		return
	}
	c.remindAt = at
	if r.armed {
		c.armReminderLocked(r, at.Sub(now))
	}
}

// RestoreReminder gives restored card ix the follow-up the manager before this one planned for it. running says this
// one acts already.
func (b *Book) RestoreReminder(ix proto.Interaction, r Reminders, running bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil || c.claimed || c.graceEnded || c.reminded || c.remindTimer != nil || c.ix.Delegating {
		return
	}
	kept, ok := r.kept(ix.ID, now)
	switch {
	case !ok:
	case kept.sent:
		c.reminded, c.remindAt = true, time.Time{}
	case kept.at.IsZero() || outlives(ix, kept.at):
	default:
		c.told, c.pushed, c.remindAt = true, true, kept.at
		if running && r.armed {
			c.armReminderLocked(r, kept.at.Sub(now))
		}
	}
}

// ArmReminders starts the timers of the follow-ups planned while this manager could not act.
func (b *Book) ArmReminders(r Reminders, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if c.claimed || c.graceEnded || c.reminded || c.remindTimer != nil || c.remindAt.IsZero() {
			continue
		}
		if outlives(c.ix, c.remindAt) {
			c.remindAt = time.Time{}
		} else if c.told && c.pushed {
			c.armReminderLocked(r, c.remindAt.Sub(now))
		}
	}
}

// StopReminders stops every timer and keeps the planned times, for the manager that takes over.
func (b *Book) StopReminders() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		c.stopReminderLocked()
	}
}

// PlannedReminders are the follow-ups of the unanswered cards, sent or planned, by card ID.
func (b *Book) PlannedReminders() map[string]ReminderState {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]ReminderState{}
	for id, c := range b.cards {
		if !c.claimed && !c.graceEnded && (c.reminded || !c.remindAt.IsZero()) {
			out[id] = ReminderState{sent: c.reminded, at: c.remindAt}
		}
	}
	return out
}

// NoteReminded marks card id's follow-up sent by the manager before this one; false when no such card waits yet.
func (b *Book) NoteReminded(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil || c.claimed || c.graceEnded {
		return false
	}
	c.reminded, c.remindAt = true, time.Time{}
	c.stopReminderLocked()
	return true
}

// SendReminder takes c's follow-up to send, once. A paused approval's is dropped: its question is being answered.
func (b *Book) SendReminder(c *Card) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isCurrentLocked(c) || c.claimed || c.graceEnded || !c.told || !c.pushed || c.reminded {
		return proto.Interaction{}, false
	}
	c.remindTimer = nil
	if a := c.prepared; a != nil && (a.terminal || a.paused) {
		return proto.Interaction{}, false
	}
	c.reminded = true
	return c.ix, true
}
