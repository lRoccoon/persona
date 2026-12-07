package meetingbot

import (
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestRecordingIDDeterministicUUIDv5(t *testing.T) {
	id := RecordingID("7000111222333")
	if id == "" {
		t.Fatal("expected non-empty recording ID")
	}
	if _, ok := recordingwire.RecordingID(id); !ok {
		t.Fatalf("RecordingID(%q) is not a valid recording UUID", id)
	}
	// Version 5 nibble and RFC 4122 variant nibble.
	if id[14] != '5' {
		t.Fatalf("UUID version char = %q, want '5' (%s)", id[14], id)
	}
	if id[19] != '8' && id[19] != '9' && id[19] != 'a' && id[19] != 'b' {
		t.Fatalf("UUID variant char = %q, want RFC 4122 variant (%s)", id[19], id)
	}
	// Stable across calls and whitespace-trimmed.
	if got := RecordingID("  7000111222333 \n"); got != id {
		t.Fatalf("whitespace-trimmed ID = %q, want %q", got, id)
	}
	// Distinct meeting IDs produce distinct recording IDs.
	if other := RecordingID("7000111222334"); other == id {
		t.Fatalf("distinct meeting IDs collided on %q", id)
	}
	// Blank meeting ID yields empty string.
	if empty := RecordingID("   "); empty != "" {
		t.Fatalf("RecordingID(blank) = %q, want empty", empty)
	}
}
