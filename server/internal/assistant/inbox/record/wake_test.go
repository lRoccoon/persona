package record

import (
	"testing"
	"time"
)

// A new key keeps the time of the last wake, and a wake keeps the key.
func TestTaskEventMarkKeepsKeyAndWake(t *testing.T) {
	first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	it := &InboxItem{}
	it.MarkTaskEvent("t", "k1")
	it.StampTaskWake("t", first)
	it.MarkTaskEvent("t", "k2")
	if m := it.TaskEventMark("t"); m.Key != "k2" || m.WakeAt == nil || !m.WakeAt.Equal(first) {
		t.Fatalf("a new key dropped the wake: %+v", m)
	}
	it.StampTaskWake("t", first.Add(time.Hour))
	if m := it.TaskEventMark("t"); m.Key != "k2" || m.WakeAt == nil || !m.WakeAt.Equal(first.Add(time.Hour)) {
		t.Fatalf("a wake dropped the key: %+v", m)
	}
	if it.ForgetTaskEvent("t"); it.TaskEventMarks != nil {
		t.Fatalf("marks left: %+v", it.TaskEventMarks)
	}
}
