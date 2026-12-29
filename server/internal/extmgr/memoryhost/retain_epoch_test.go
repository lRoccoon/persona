package memoryhost

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestRetainChatEpochManifest(t *testing.T) {
	grant := retainGrant{binding: &Binding{}}
	event, m := retainEvent(3, "revision", "body")
	m.Ref.EpochStart = true
	other := m.Ref
	other.Day = "2026-01-02"
	event.SourceRefs = []kbwire.DurableSourceRef{m.Ref, other}
	params := retainParams(grant, event, m)
	if params.Epoch != "source-generation" || len(params.EpochSegments) != 2 || params.EpochSegments[0] != params.SourceRef.Segment || params.EpochSegments[1] != retainIdentity("archive-stream", params.Epoch, other.Day) {
		t.Fatal(params)
	}
	m.Ref.EpochStart = false
	if delta := retainParams(grant, event, m); delta.Epoch != params.Epoch || len(delta.EpochSegments) != 0 {
		t.Fatal(delta)
	}
}

func TestRetainSourceTimestampOffset(t *testing.T) {
	event, m := retainEvent(3, "revision", "body")
	for _, stamp := range []string{"2026-01-01T17:52:00.123+08:00", "2026-01-01T09:52:00.123Z", "2026-01-01T06:22:00.123-03:30"} {
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatal(err)
		}
		m.Ref.ObservedAt = at
		if got := retainParams(retainGrant{binding: &Binding{}}, event, m).Timestamp; got != stamp {
			t.Fatalf("got %s want %s", got, stamp)
		}
	}
}
