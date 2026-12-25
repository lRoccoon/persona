package sessioncache

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestOverlayArchivedInfo(t *testing.T) {
	changed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	row := proto.Session{
		Title: "Archived title", ReadOnlyReason: "archived",
		ArchiveChangedAt: &changed,
	}
	row.SetArchiveSource(&proto.ArchiveSource{Kind: proto.ArchiveSourceAssistant})
	obj := map[string]any{
		"machine_id": "node-machine",
		"title":      "node title",
		"empty":      "",
	}
	OverlayArchivedInfo(obj, row, "m1", "s1")
	if obj["archived"] != true {
		t.Fatalf("archived = %#v", obj["archived"])
	}
	if obj["machine_id"] != "node-machine" || obj["title"] != "node title" {
		t.Fatal("a non-empty node value was overwritten")
	}
	if obj["session_id"] != "s1" || obj["read_only_reason"] != "archived" {
		t.Fatalf("missing fallback fields: %#v", obj)
	}
	if obj["archive_changed_at"] != &changed {
		t.Fatalf("archive_changed_at = %#v", obj["archive_changed_at"])
	}
	src, ok := obj["archive_source"].(*proto.ArchiveSource)
	if !ok || src.Kind != proto.ArchiveSourceAssistant {
		t.Fatalf("archive_source = %#v", obj["archive_source"])
	}

	zero := proto.Session{Title: "t"}
	obj = map[string]any{}
	OverlayArchivedInfo(obj, zero, "m1", "s1")
	if _, present := obj["archive_changed_at"]; present {
		t.Fatal("zero archive change time added")
	}
	if _, present := obj["archive_source"]; present {
		t.Fatal("nil archive source added")
	}
}

func TestResolveInfoRequiresReadableExactHistory(t *testing.T) {
	for _, raw := range []string{
		`{"session_id":"s"}`,
		`{"session_id":"s","transcript_path":"/cached"}`,
		`{"session_id":"s","history_unavailable":false}`,
		`{"session_id":"s","history_unavailable":true,"transcript_path":"/log"}`,
	} {
		body, err := ResolveInfo([]byte(raw), nil, proto.Session{}, false, "m", "s", "owner", nil)
		if err != nil || string(body) != raw {
			t.Errorf("configuration changed: %s, %v", body, err)
		}
	}
	for _, raw := range []string{
		`{"session_id":"other","history_unavailable":false,"transcript_path":"/log"}`,
		`{"session_id":"s","machine_id":"other","history_unavailable":false,"transcript_path":"/log"}`,
		`{"session_id":"other","deleted":true}`,
		`{"session_id":"other","status":"deleted"}`,
		`{"session_id":"s","machine_id":"other","deleted":true}`,
		`{"session_id":"","deleted":true}`,
	} {
		body, err := ResolveInfo([]byte(raw), nil, proto.Session{}, false, "m", "s", "owner", nil)
		if !errors.Is(err, ErrInfoIdentityMismatch) || body != nil {
			t.Errorf("conflicting identity %s = (%s, %v), want (nil, ErrInfoIdentityMismatch)", raw, body, err)
		}
	}
}

func TestResolveInfoDeletionBeforeArchiveFallback(t *testing.T) {
	const sid = "abcd1234"
	at := time.Now().UTC()
	deleted := map[string]time.Time{sid: at}
	missing := &rpc.Error{Code: proto.CodeNotFound}
	gone := &rpc.Error{Code: "conversation_deleted"}
	archived := proto.Session{SessionID: sid, Status: proto.StatusOffline, Archived: true}
	tombstone := archived
	tombstone.SetDeleted(true)
	raw, _ := json.Marshal(map[string]any{"session_id": sid, "history_unavailable": false, "transcript_path": "/log", "last_activity": at})
	for _, tc := range []struct {
		name  string
		row   proto.Session
		raw   json.RawMessage
		err   error
		notes map[string]time.Time
		want  error
	}{
		{"tombstone wins over raw and notes", tombstone, raw, nil, deleted, ErrSessionDeleted},
		{"node conversation_deleted beats archive and notes", archived, nil, gone, deleted, ErrSessionDeleted},
		{"payload deleted flag beats notes", proto.Session{}, json.RawMessage(`{"deleted":true}`), nil, deleted, ErrSessionDeleted},
		{"payload status deleted beats notes", proto.Session{}, json.RawMessage(`{"status":"deleted"}`), nil, deleted, ErrSessionDeleted},
		{"listed archived hidden by sessions.deleted", archived, raw, nil, deleted, ErrSessionHidden},
		{"unlisted not_found hidden by sessions.deleted", proto.Session{}, nil, missing, deleted, ErrSessionHidden},
		{"unlisted history hidden by sessions.deleted", proto.Session{}, raw, nil, deleted, ErrSessionHidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := ResolveInfo(tc.raw, tc.err, tc.row, tc.row.SessionID != "", "m", sid, "owner", tc.notes)
			if !errors.Is(err, tc.want) || body != nil {
				t.Errorf("got (%s, %v), want (nil, %v)", body, err, tc.want)
			}
		})
	}
	if _, err := ResolveInfo(nil, missing, proto.Session{}, false, "m", sid, "owner", nil); err != missing {
		t.Fatalf("ordinary prefix lookup lost the node miss: %v", err)
	}
	deleted[sid] = at.Add(-time.Second)
	body, err := ResolveInfo(raw, nil, proto.Session{}, false, "m", sid, "owner", deleted)
	var row proto.Session
	if err != nil || json.Unmarshal(body, &row) != nil || row.Archived || row.Manager != "owner" || row.Title != sid {
		t.Fatalf("newer activity did not restore read-only history: %s, %v", body, err)
	}
}
