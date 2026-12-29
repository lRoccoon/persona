package inboxreconcile

import (
	"testing"
)

func TestKeepUndeliveredNotes(t *testing.T) {
	type note struct {
		id       string
		deferred bool
	}
	isDef := func(n note) bool { return n.deferred }

	t.Run("concurrent deferred drop preserves earlier deferred and drops delivered ready note", func(t *testing.T) {
		// Original queue: [N0(def), N1(ready), N2(def)]. deliverNotes snapshots delivered=[N1(ready)].
		// Concurrently dropDeferredTaskProgressLocked removes N2(def), shortening pending to [N0(def), N1(ready)].
		pending := []note{{id: "N0", deferred: true}, {id: "N1", deferred: false}}
		got := KeepUndeliveredNotes(pending, []note{{id: "N1", deferred: false}}, isDef)
		if len(got) != 1 || got[0] != (note{id: "N0", deferred: true}) {
			t.Fatalf("got %+v, want [N0(def)]", got)
		}
	})
	t.Run("concurrent duplicate arrival after delivered note is preserved", func(t *testing.T) {
		pending := []note{{id: "N0", deferred: true}, {id: "N1", deferred: false}, {id: "N1", deferred: false}}
		got := KeepUndeliveredNotes(pending, []note{{id: "N1", deferred: false}}, isDef)
		if len(got) != 2 || got[0] != (note{id: "N0", deferred: true}) || got[1] != (note{id: "N1", deferred: false}) {
			t.Fatalf("got %+v, want [N0(def), N1(ready)]", got)
		}
	})
	t.Run("head-trimmed queue still consumes surviving delivered suffix", func(t *testing.T) {
		pending := []note{{id: "D1", deferred: false}, {id: "D2", deferred: false}}
		got := KeepUndeliveredNotes(pending, []note{{id: "D0", deferred: false}, {id: "D1", deferred: false}}, isDef)
		if len(got) != 1 || got[0] != (note{id: "D2", deferred: false}) {
			t.Fatalf("got %+v, want [D2(ready)]", got)
		}
	})
	t.Run("concurrently admitted earlier note is preserved while delivered note is removed", func(t *testing.T) {
		pending := []note{{id: "N0", deferred: false}, {id: "N1", deferred: false}}
		got := KeepUndeliveredNotes(pending, []note{{id: "N1", deferred: false}}, isDef)
		if len(got) != 1 || got[0] != (note{id: "N0", deferred: false}) {
			t.Fatalf("got %+v, want [N0(ready)]", got)
		}
	})
}
