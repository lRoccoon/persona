package sidebar

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTreeAgentHidden(t *testing.T) {
	deletedRow := proto.Session{SessionID: "s-del"}
	deletedRow.SetDeleted(true)

	cases := []struct {
		name         string
		row          proto.Session
		listed       bool
		archivedSnap bool
		hubHidden    bool
		want         bool
	}{
		{
			name:   "live listed session stays visible",
			row:    proto.Session{SessionID: "s1", State: proto.StateIdle},
			listed: true,
			want:   false,
		},
		{
			name:         "listed unarchived session wins over stale archive snapshot",
			row:          proto.Session{SessionID: "s1", State: proto.StateIdle, Archived: false},
			listed:       true,
			archivedSnap: true,
			want:         false,
		},
		{
			name:   "listed archived session is hidden",
			row:    proto.Session{SessionID: "s1", Archived: true},
			listed: true,
			want:   true,
		},
		{
			name:   "listed deleted session is hidden",
			row:    deletedRow,
			listed: true,
			want:   true,
		},
		{
			name:      "listed session hidden by hub deletion note",
			row:       proto.Session{SessionID: "s1", Status: proto.StatusDone},
			listed:    true,
			hubHidden: true,
			want:      true,
		},
		{
			name:         "unlisted session archived in snapshot is hidden",
			listed:       false,
			archivedSnap: true,
			want:         true,
		},
		{
			name:      "unlisted session with hub deletion note is hidden",
			listed:    false,
			hubHidden: true,
			want:      true,
		},
		{
			name:   "unlisted offline session without archive or deletion stays visible",
			listed: false,
			want:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TreeAgentHidden(tc.row, tc.listed, tc.archivedSnap, tc.hubHidden); got != tc.want {
				t.Fatalf("TreeAgentHidden(%+v, listed=%v, archivedSnap=%v, hubHidden=%v) = %v, want %v",
					tc.row, tc.listed, tc.archivedSnap, tc.hubHidden, got, tc.want)
			}
		})
	}
}
