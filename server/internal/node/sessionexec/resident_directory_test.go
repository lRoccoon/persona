package sessionexec

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// Three logical connections replace one another on the same resident Directory:
// the Directory and its queues stay the same pointers, the fence generation
// increments, and an old connection's admission is rejected at the boundary.
func TestResidentDirectorySurvivesThreeReplacements(t *testing.T) {
	d := NewDirectory()
	writes, recovery := d.Writes(), d.Recovery()
	var bindings [3]*Binding[context.Context]
	for i := range bindings {
		bindings[i] = d.Connect(context.Background())
		if want := uint64(i + 1); bindings[i].Generation() != want {
			t.Fatalf("binding %d generation = %d, want %d", i, bindings[i].Generation(), want)
		}
		if !bindings[i].Current() {
			t.Fatalf("binding %d is not current", i)
		}
	}
	if d.Writes() != writes || d.Recovery() != recovery {
		t.Fatal("the resident Directory's queues were rebuilt on reconnect")
	}
	for i, old := range bindings[:2] {
		if old.Current() {
			t.Fatalf("generation %d still current after replacement", old.Generation())
		}
		if err := (Admission{}).On(old).Check(); !errors.Is(err, context.Canceled) {
			t.Fatalf("old admission %d Check = %v, want context.Canceled", i, err)
		}
		_, err := d.Begin(context.Background(), "s", Admission{}.On(old), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Begin on old generation %d = %v, want context.Canceled", i, err)
		}
	}
	if !bindings[2].Current() {
		t.Fatal("the newest binding must stay current")
	}
	if got := (*Binding[context.Context])(nil).Generation(); got != 0 {
		t.Fatalf("nil binding generation = %d, want 0", got)
	}
}

// Many reconnects and concurrent queue use on one Directory must be race-free
// and leave every binding with a distinct, monotonically growing generation.
func TestResidentDirectoryConcurrentReconnects(t *testing.T) {
	d := NewDirectory()
	const n = 64
	var wg sync.WaitGroup
	gens := make(chan uint64, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			b := d.Connect(context.Background())
			gens <- b.Generation()
			release := d.Writes().Take("s")
			release()
			_ = d.Input().Pending("s")
		}(i)
	}
	wg.Wait()
	close(gens)
	seen := map[uint64]bool{}
	for g := range gens {
		if g == 0 || seen[g] {
			t.Fatalf("duplicate or zero generation %d", g)
		}
		seen[g] = true
	}
	if len(seen) != n {
		t.Fatalf("saw %d distinct generations, want %d", len(seen), n)
	}
}
