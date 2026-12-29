package orphans

import (
	"testing"
	"time"
)

func TestApplyRecordsSuccess(t *testing.T) {
	now := time.Unix(1000, 0)
	b := &Book{}
	o := NewObservation("closed", now.Add(-time.Minute), "k", "box", "s1", "detail")
	changed := b.Apply(NewRound(now, nil, nil, map[string]Observation{"t1": o}), func() {})
	if !changed {
		t.Fatal("first observation must change the book")
	}
	got, ok := b.Snapshot("t1")
	if !ok || got.Reason() != "closed" || got.Key() != "k" || !got.Since().Equal(now.Add(-time.Minute)) {
		t.Fatalf("snapshot = %+v ok=%v", got, ok)
	}
	if at := b.SeenAt("t1"); !at.Equal(now) {
		t.Fatalf("seen = %v, want %v", at, now)
	}
}

func TestApplyOfflineGraceBlocksFirstSight(t *testing.T) {
	now := time.Unix(2000, 0)
	b := &Book{}
	o := NewObservation("offline", now, "k", "box", "s1", "")
	if changed := b.Apply(NewRound(now, nil, nil, map[string]Observation{"t1": o}), func() {}); changed {
		t.Fatal("a first offline observation inside the reconnect grace must not be published")
	}
	if _, ok := b.Snapshot("t1"); ok {
		t.Fatal("offline observation inside grace was stored")
	}
	if at := b.SeenAt("t1"); !at.Equal(now) {
		t.Fatalf("seen recorded before grace expiry: %v", at)
	}
	// After the grace, the same offline observation is published.
	later := now.Add(OfflineAfter + time.Minute)
	if changed := b.Apply(NewRound(later, nil, nil, map[string]Observation{"t1": o}), func() {}); !changed {
		t.Fatal("offline observation after grace must be published")
	}
	if _, ok := b.Snapshot("t1"); !ok {
		t.Fatal("offline observation missing after grace")
	}
}

func TestApplyUnknownPreservesObservationAndSeen(t *testing.T) {
	now := time.Unix(3000, 0)
	b := &Book{}
	o := NewObservation("closed", now.Add(-time.Hour), "k", "box", "s1", "")
	b.Apply(NewRound(now, nil, nil, map[string]Observation{"t1": o}), func() {})
	seen := b.SeenAt("t1")

	// A decision wait clears the finding but the unknown set preserves it and its first-seen time.
	changed := b.Apply(NewRound(now.Add(time.Minute), map[string]bool{"t1": true}, nil, nil), func() {})
	if changed {
		t.Fatal("preserved observation should not count as a change")
	}
	got, ok := b.Snapshot("t1")
	if !ok || got.Reason() != "closed" {
		t.Fatalf("observation lost on unknown pass: %+v ok=%v", got, ok)
	}
	if at := b.SeenAt("t1"); !at.Equal(seen) {
		t.Fatalf("seen changed: got %v want %v", at, seen)
	}
}

// A reader that sees the new findings must also see the to-do revision that goes with them, so a change is announced
// before the lock is released, and an unchanged pass announces nothing.
func TestAChangeIsAnnouncedUnderTheLock(t *testing.T) {
	now := time.Unix(4000, 0)
	b := &Book{}
	told := 0
	announce := func() {
		told++
		if b.mu.TryLock() {
			b.mu.Unlock()
			t.Error("the change was announced after the lock was released")
			return
		}
		if _, ok := b.now["t1"]; !ok {
			t.Error("the change was announced before the finding was in place")
		}
	}
	round := func(at time.Time) Round {
		return NewRound(at, nil, nil, map[string]Observation{"t1": NewObservation("closed", now, "k", "box", "s1", "")})
	}
	if !b.Apply(round(now), announce) || told != 1 {
		t.Fatalf("a new finding was announced %d times, want 1", told)
	}
	if b.Apply(round(now.Add(time.Minute)), announce) || told != 1 {
		t.Fatalf("an unchanged pass was announced: %d", told)
	}
}
