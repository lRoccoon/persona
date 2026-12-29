package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
)

// How long a card that reached the user through an escalation is remembered unanswered (it expired, was cancelled or
// its node went), and how long a dialog made again counts as the same one.
const (
	escalatedFor            = 48 * time.Hour
	escalatedFingerprintFor = 2 * time.Hour
)

// Escalation is how a card reached the user through its supervisor.
type Escalation struct {
	todo                 string
	at                   time.Time
	explicit             bool
	level, key, whyOwner string
	inApp                bool
}

// Todo is the task the card was escalated for ("" for none).
func (e Escalation) Todo() string { return e.todo }

// Explicit reports that a supervisor asked for it, InApp that it only went back to the app's controls.
func (e Escalation) Explicit() bool { return e.explicit }
func (e Escalation) InApp() bool    { return e.inApp }

// Push is how the user is to be pushed: the level, the related key and why it is the owner's.
func (e Escalation) Push() (level, key, whyOwner string) { return e.level, e.key, e.whyOwner }

// escalations are the cards the user got through an escalation, by card ID, and the fingerprints of their dialogs.
// They are decided on together with the cards, so they are under Book's lock.
type escalations struct {
	loaded       bool
	cards        map[string]Escalation
	fingerprints map[string]time.Time
}

func (e *escalations) init() {
	if e.cards == nil {
		e.cards = map[string]Escalation{}
	}
	if e.fingerprints == nil {
		e.fingerprints = map[string]time.Time{}
	}
}

func (e *escalations) noteLocked(id, fingerprint string, esc Escalation) {
	e.init()
	e.cards[id] = esc
	if fingerprint != "" {
		e.fingerprints[fingerprint] = esc.at
	}
}

func (e *escalations) snapshotLocked(now time.Time) cardburst.EscalatedSnapshot {
	return cardburst.PruneAndSnapshotEscalated(now, escalatedFor, escalatedFingerprintFor, len(e.cards), len(e.fingerprints),
		func(keep func(string, string, time.Time, bool, string, string, string, bool) bool) {
			for id, c := range e.cards {
				if !keep(id, c.todo, c.at, c.explicit, c.level, c.key, c.whyOwner, c.inApp) {
					delete(e.cards, id)
				}
			}
		},
		func(keep func(string, time.Time) bool) {
			for fp, at := range e.fingerprints {
				if !keep(fp, at) {
					delete(e.fingerprints, fp)
				}
			}
		})
}

// EscalationsLoaded reports whether the stored escalations were read.
func (b *Book) EscalationsLoaded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.escalations.loaded
}

// RestoreEscalations adds the stored escalations once; what this process noted meanwhile wins.
func (b *Book) RestoreEscalations(stored cardburst.EscalatedSnapshot, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := &b.escalations
	if e.loaded {
		return
	}
	e.init()
	cardburst.RestoreEscalated(stored, now, escalatedFor, escalatedFingerprintFor,
		func(id string) bool { _, ok := e.cards[id]; return ok },
		func(id, todo string, at time.Time, explicit bool, level, key, whyOwner string, inApp bool) {
			e.cards[id] = Escalation{todo: todo, at: at, explicit: explicit, level: level, key: key, whyOwner: whyOwner, inApp: inApp}
		},
		func(fp string) bool { _, ok := e.fingerprints[fp]; return ok },
		func(fp string, at time.Time) { e.fingerprints[fp] = at })
	e.loaded = true
}

// EscalationOf is the escalation card id reached the user by, or that of the same dialog made again.
func (b *Book) EscalationOf(id, fingerprint string, now time.Time) (Escalation, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.escalations.cards[id]; ok && now.Sub(c.at) <= escalatedFor {
		return c, true
	}
	if fingerprint != "" {
		if at, ok := b.escalations.fingerprints[fingerprint]; ok && now.Sub(at) <= escalatedFingerprintFor {
			return Escalation{at: at, explicit: true}, true
		}
	}
	return Escalation{}, false
}

// SettleEscalation forgets card id's escalation, its answer being in, and the dialog's fingerprint when it was
// resolved. The snapshot is to be saved when changed.
func (b *Book) SettleEscalation(id, fingerprint string, resolved bool, now time.Time) (esc Escalation, found bool, snap cardburst.EscalatedSnapshot, changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := &b.escalations
	esc, found = e.cards[id]
	changed = found
	delete(e.cards, id)
	if resolved && fingerprint != "" {
		if _, ok := e.fingerprints[fingerprint]; ok {
			delete(e.fingerprints, fingerprint)
			changed = true
		}
	}
	if changed {
		snap = e.snapshotLocked(now)
	}
	return esc, found, snap, changed
}
