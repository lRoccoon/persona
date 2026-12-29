package panes

import (
	"sync/atomic"
	"time"
)

// Wait is the waiting row of a Codex whose thread is not known yet: who it is, and what a scan heard of its thread. It
// is told apart by the object, never by its id alone: clearing a session that fails, and a restart, make a new row with
// the id of the one before, and what was begun for the old row must not act on the new one.
type Wait struct {
	id, pane, cwd string
	began         time.Time
	manual        bool
	excluded      string
	heard         atomic.Pointer[heard]
}

type heard struct{ reported, titled string }

// NewWait is the waiting row id of the Codex run in pane at began, in the directory cwd. manual: the user opened it, not
// Persona. excluded is the thread the pane ran before it was cleared, "" for none. The row waits once a PaneBook has it.
func NewWait(id, pane, cwd string, began time.Time, manual bool, excluded string) *Wait {
	return &Wait{id: id, pane: pane, cwd: cwd, began: began, manual: manual, excluded: excluded}
}

// ID is the row's id, "" for no row (nil).
func (w *Wait) ID() string {
	if w == nil {
		return ""
	}
	return w.id
}

func (w *Wait) Pane() string { return w.pane }
func (w *Wait) Cwd() string  { return w.cwd }

// Began is when Codex was run in the pane: a thread that began before it is not the row's.
func (w *Wait) Began() time.Time { return w.began }

// Manual says that the tab is the user's: only the row itself has a session record, with no launcher.
func (w *Wait) Manual() bool { return w.manual }

// Excluded is the thread the pane ran before it was cleared, which is never the row's.
func (w *Wait) Excluded() string { return w.excluded }

// Threads are the thread the terminal's Codex integration names for the pane and the one its title names, "" for none.
func (w *Wait) Threads() (reported, titled string) {
	if h := w.heard.Load(); h != nil {
		return h.reported, h.titled
	}
	return "", ""
}

// NoteThreads keeps what a scan that committed heard (WithHeard). It is all that changes in a row.
func (w *Wait) NoteThreads(reported, titled string) { w.heard.Store(&heard{reported, titled}) }
