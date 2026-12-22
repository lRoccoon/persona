package taskapp

import (
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

func TestIdleAgyCompactIsLiveOnly(t *testing.T) {
	for _, tc := range []struct {
		name, status, source string
		capable, want        bool
	}{
		{"idle", proto.StatusIdle, proto.SourceRuntime, true, true},
		{"done", proto.StatusDone, proto.SourceRuntime, true, true},
		{"old node", proto.StatusIdle, proto.SourceRuntime, false, false},
		{"busy", proto.StatusWorking, proto.SourceRuntime, true, false},
		{"pane", proto.StatusIdle, "", true, false},
		{"offline", proto.StatusOffline, proto.SourceRuntime, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := proto.Session{Agent: "agy", SourceKind: tc.source, Status: tc.status,
				Capabilities: &proto.SessionCapabilities{Send: true, IdleCompactIfFull: tc.capable}}
			if IdleAgyCompact(c) != tc.want || Compactable(c, "codex_app", true) {
				t.Fatalf("unexpected compaction permission for %s", tc.name)
			}
		})
	}
}
