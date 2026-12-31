package source

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNoteWatchWakeUndo(t *testing.T) {
	desk, now := NewDesk(nil, nil, nil), time.Now().UTC()
	note := func(id w.ExternalWatchID) (undo func()) { return desk.NoteWatchWake("server", "chat", id, now, now) }
	is := func(step string, want w.ExternalWatchID) {
		t.Helper()
		if mark, live := desk.ActiveWatchWake("server", "chat", now); mark.WatchID() != want || live != (want != "") {
			t.Fatalf("%s: mark = %q (live %v), want %q", step, mark.WatchID(), live, want)
		}
	}
	undoFirst := note("first")
	undoFirst()
	is("undone without an earlier wake", "")

	note("running")
	undoSecond := note("second")
	is("marked", "second")
	undoSecond()
	is("undone during an earlier wake", "running")

	undoThird := note("third")
	desk.ClearWatchWake("chat") // the owner wrote in the meantime
	undoThird()
	is("undone after the owner took over", "")

	note("")() // marks nothing, so there is nothing to take back
	is("undone without a watch", "")
}
