package logicalrow

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func activeSegment(id, machine, sid string) conversationlog.Segment {
	var seg conversationlog.Segment
	seg.ID, seg.MachineID, seg.SessionID, seg.State = id, machine, sid, "active"
	return seg
}

func aliasSame(aliases map[string]string) func(string, string) bool {
	canon := func(m string) string {
		if to, ok := aliases[m]; ok {
			return to
		}
		return m
	}
	return func(a, b string) bool {
		return a != "" && b != "" && canon(a) == canon(b)
	}
}

func TestDedupeConversationsPrefersMigratedPrimaryHostOverRemoteRuntimeCopy(t *testing.T) {
	tOld := time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	same := aliasSame(map[string]string{"MacMiniWork1": "mini3"})
	logical := []db.LogicalConversation{
		{
			MachineID: "MacMiniWork1",
			SessionID: "agy-offline-chat",
			Segments:  []conversationlog.Segment{activeSegment("seg1", "mini3", "agy-seg-1")},
		},
		{
			MachineID: "MacMiniWork1",
			SessionID: "agy-main",
			Segments:  []conversationlog.Segment{activeSegment("seg-main", "mini3", "agy-seg-main")},
		},
		// Even a stale bogus logical row created on mini1 must not beat the primary host row.
		{
			MachineID: "mini1",
			SessionID: "agy-main",
			Segments:  []conversationlog.Segment{activeSegment("seg-bogus", "mini1", "agy-main")},
		},
	}
	explicit := func(sid string) string {
		return ExplicitOwner(sid, "agy-main", "MacMiniWork1", "agy-bg", "MacMiniWork1", "mini3", "")
	}

	// Put the remote mini1 copies FIRST to prove ordering cannot let mini1 win.
	rows := []proto.Session{
		{MachineID: "mini1", SessionID: "agy-offline-chat", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: tNew},
		{MachineID: "mini1", SessionID: "agy-main", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: tOld},
		{MachineID: "mini1", SessionID: "agy-remote-only", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tOld},
		{MachineID: "MacMiniWork1", SessionID: "agy-offline-chat", Assistant: true, Status: proto.StatusOffline, State: proto.StateOffline, LogicalPlaceholder: true},
		{MachineID: "MacMiniWork1", SessionID: "agy-main", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: tNew},
		{MachineID: "mini3", SessionID: "agy-host-only", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tNew},
	}

	got := DedupeConversations(rows, "mini3", explicit, same, logical)
	if len(got) != 4 {
		t.Fatalf("len(DedupeConversations) = %d, want 4: %+v", len(got), got)
	}
	want := map[string]string{
		"agy-offline-chat": "MacMiniWork1",
		"agy-main":         "MacMiniWork1",
		"agy-remote-only":  "mini1",
		"agy-host-only":    "mini3",
	}
	for _, row := range got {
		if want[row.SessionID] != row.MachineID {
			t.Errorf("session %s: got machine %q, want %q", row.SessionID, row.MachineID, want[row.SessionID])
		}
	}
}

func TestDedupeConversationsWorksWithoutMachineAliasesViaActiveSegmentOnPrimary(t *testing.T) {
	logical := []db.LogicalConversation{
		{
			MachineID: "OldHub",
			SessionID: "chat-1",
			Segments:  []conversationlog.Segment{activeSegment("seg1", "NewHub", "chat-1-seg2")},
		},
	}
	rows := []proto.Session{
		{MachineID: "mini1", SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: time.Now()},
		{MachineID: "OldHub", SessionID: "chat-1", Assistant: true, Status: proto.StatusOffline, State: proto.StateOffline, LogicalPlaceholder: true},
	}
	got := DedupeConversations(rows, "NewHub", nil, nil, logical)
	if len(got) != 1 || got[0].MachineID != "OldHub" {
		t.Fatalf("got %+v, want single row on OldHub", got)
	}
}

func TestDedupeConversationsPrefersExactPrimaryHostOverAliasForUnswitchedSession(t *testing.T) {
	same := aliasSame(map[string]string{"MacMiniWork1": "mini3"})
	ts := time.Date(2026, 12, 6, 9, 34, 0, 0, time.UTC)
	rows := []proto.Session{
		{MachineID: "MacMiniWork1", SessionID: "agy-unswitched", Assistant: true, Status: proto.StatusIdle, UpdatedAt: ts},
		{MachineID: "mini3", SessionID: "agy-unswitched", Assistant: true, Status: proto.StatusIdle, UpdatedAt: ts},
	}
	got := DedupeConversations(rows, "mini3", nil, same, nil)
	if len(got) != 1 || got[0].MachineID != "mini3" {
		t.Fatalf("got %+v, want single row on mini3", got)
	}
}

func TestIsShadowedAssistantIsAsymmetricAndProtectsAuthoritativeOwner(t *testing.T) {
	same := aliasSame(map[string]string{"MacMiniWork1": "mini3"})
	logical := []db.LogicalConversation{
		{
			MachineID: "MacMiniWork1",
			SessionID: "agy-migrated",
			Segments:  []conversationlog.Segment{activeSegment("s1", "mini3", "seg1")},
		},
		{
			MachineID: "mini1",
			SessionID: "agy-migrated",
			Segments:  []conversationlog.Segment{activeSegment("s2", "mini1", "agy-migrated")},
		},
		{
			MachineID: "remote-a",
			SessionID: "agy-peer-tie",
			Segments:  []conversationlog.Segment{activeSegment("s3", "remote-a", "agy-peer-tie")},
		},
		{
			MachineID: "remote-b",
			SessionID: "agy-peer-tie",
			Segments:  []conversationlog.Segment{activeSegment("s4", "remote-b", "agy-peer-tie")},
		},
	}
	explicit := func(sid string) string {
		return ExplicitOwner(sid, "agy-main", "MacMiniWork1", "agy-bg", "", "mini3", "")
	}
	// mini3 (the primary host) lists the main conversation, the background supervisor and its own plain chat.
	lists := func(machine, sid string) bool {
		return same(machine, "mini3") && slices.Contains([]string{"agy-main", "agy-bg", "agy-plain-primary"}, sid)
	}

	for _, sid := range []string{"agy-main", "agy-bg", "agy-migrated", "agy-plain-primary"} {
		if !IsShadowedAssistant("mini1", sid, "mini3", explicit, same, logical, lists) {
			t.Errorf("expected mini1/%s to be shadowed", sid)
		}
	}
	for _, tc := range [][2]string{
		{"MacMiniWork1", "agy-main"},
		{"mini3", "agy-bg"},
		{"MacMiniWork1", "agy-migrated"},
		{"mini3", "agy-plain-primary"},
		{"mini1", "agy-mini1-only"},
		{"remote-a", "agy-peer-tie"},
		{"remote-b", "agy-peer-tie"},
	} {
		if IsShadowedAssistant(tc[0], tc[1], "mini3", explicit, same, logical, lists) {
			t.Errorf("expected %s/%s NOT to be shadowed", tc[0], tc[1])
		}
	}

	hidden := ShadowedAssistantKeys("mini1", []proto.Session{
		{SessionID: "agy-migrated", Assistant: true},
		{SessionID: "agy-main", Assistant: false},
		{SessionID: "agy-mini1-only", Assistant: true},
	}, "mini3", explicit, same, logical, lists)
	if len(hidden) != 1 || !hidden[[2]string{"mini1", "agy-migrated"}] {
		t.Fatalf("ShadowedAssistantKeys = %+v, want only mini1/agy-migrated", hidden)
	}
}

// A direction recorded under a former hub's machine id (kept across a migration without machine_aliases) names a
// machine that carries no copy of the conversation: it must not hide the only real copy on the primary host, which
// left the apps with no row for the direction at all (exact lookup empty, the composer "unavailable").
func TestIsShadowedAssistantIgnoresExplicitOwnerWithoutCopy(t *testing.T) {
	same := aliasSame(nil)
	logical := []db.LogicalConversation{
		{MachineID: "host-new", SessionID: "dir-moved", Segments: []conversationlog.Segment{activeSegment("s1", "host-new", "dir-moved")}},
		// a legacy root on a reconnected former host: managed, but neither primary nor the recorded owner
		{MachineID: "devbox", SessionID: "dir-moved", Segments: []conversationlog.Segment{activeSegment("s2", "devbox", "dir-moved")}},
		{MachineID: "host-new", SessionID: "dir-owned", Segments: []conversationlog.Segment{activeSegment("s3", "host-new", "dir-owned")}},
	}
	explicit := func(sid string) string {
		// both directions were recorded under the former hub's own id
		return ExplicitOwner(sid, "agy-main", "host-new", "", "", "host-new", "old-hub")
	}
	lists := func(machine, sid string) bool {
		switch machine {
		case "host-new":
			return sid == "dir-moved" || sid == "dir-owned" || sid == "agy-main"
		case "old-hub":
			return sid == "dir-owned" // old-hub still runs dir-owned
		}
		return false
	}
	if IsShadowedAssistant("host-new", "dir-moved", "host-new", explicit, same, logical, lists) {
		t.Fatal("host-new/dir-moved hidden by a recorded owner that carries no copy")
	}
	if hidden := ShadowedAssistantKeys("host-new", []proto.Session{{SessionID: "dir-moved", Assistant: true}}, "host-new", explicit, same, logical, lists); len(hidden) != 0 {
		t.Fatalf("ShadowedAssistantKeys = %+v, want none", hidden)
	}
	// the legacy copy on the former host still yields to the primary host's
	if !IsShadowedAssistant("devbox", "dir-moved", "host-new", explicit, same, logical, lists) {
		t.Fatal("devbox/dir-moved should stay shadowed by the primary host's copy")
	}
	// an owner that does carry its conversation keeps its authority
	if !IsShadowedAssistant("host-new", "dir-owned", "host-new", explicit, same, logical, lists) {
		t.Fatal("host-new/dir-owned should be shadowed by the recorded owner that lists it")
	}
}

func TestConversationSpaceIDsDeduplicatesInOrder(t *testing.T) {
	c := &db.LogicalConversation{
		MachineID: "MacMiniWork1",
		SessionID: "root-id",
		Segments: []conversationlog.Segment{
			activeSegment("s1", "mini3", "root-id"),
			activeSegment("s2", "mini3", "seg-2"),
		},
	}
	got := ConversationSpaceIDs(c, "", "root-id", "extra-id")
	want := []string{"root-id", "extra-id", "seg-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("ConversationSpaceIDs = %v, want %v", got, want)
	}
}
