package assistant

import (
	"iter"
	"maps"
)

// Processes indexes a live conversation by its public session and by the
// provisional key used before a thread is assigned. Its owner serializes
// updates together with turn recovery and spare selection.
type Processes[P comparable] struct {
	bySession map[string]P
	byKey     map[string]P
}

func (d *Processes[P]) Register(id, key string, p P) {
	if id != "" {
		if d.bySession == nil {
			d.bySession = map[string]P{}
		}
		d.bySession[id] = p
	}
	if key != "" {
		if d.byKey == nil {
			d.byKey = map[string]P{}
		}
		d.byKey[key] = p
	}
}

// Forget removes only the exiting generation. The two names can be
// reassigned independently when a new process resumes the same session.
func (d *Processes[P]) Forget(id, key string, p P) bool {
	if key != "" && d.byKey[key] == p {
		delete(d.byKey, key)
	}
	if current, ok := d.bySession[id]; ok && current == p {
		delete(d.bySession, id)
		return true
	}
	return false
}

// ForgetProc removes p by identity from the session index and from every
// provisional key bound to exactly p, so a discard that holds the proc but not
// its key cannot leave a stale index entry. A same-id replacement survives:
// only entries whose value is p are removed. It reports whether the session
// index held p.
func (d *Processes[P]) ForgetProc(id string, p P) bool {
	removed := false
	if current, ok := d.bySession[id]; ok && current == p {
		delete(d.bySession, id)
		removed = true
	}
	for key, current := range d.byKey {
		if current == p {
			delete(d.byKey, key)
		}
	}
	return removed
}

// Drain transfers session ownership and drops all provisional keys.
func (d *Processes[P]) Drain() map[string]P {
	active := d.bySession
	*d = Processes[P]{}
	return active
}

func (d *Processes[P]) Session(id string) P          { return d.bySession[id] }
func (d *Processes[P]) Provisional(key string) P     { return d.byKey[key] }
func (d *Processes[P]) Has(id string) bool           { _, ok := d.bySession[id]; return ok }
func (d *Processes[P]) Count() int                   { return len(d.bySession) }
func (d *Processes[P]) Active() iter.Seq2[string, P] { return maps.All(d.bySession) }
func (d *Processes[P]) Keys() iter.Seq2[string, P]   { return maps.All(d.byKey) }
