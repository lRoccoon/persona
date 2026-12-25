package nodekit_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A cold open must work past the offline window without making the id a delivery target.
// Then hide the conversation (recoverable Agent deletion), restore it on newer activity, and remove the file.
func TestSessionInfoOutsideOfflineWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	const sid = "44444444-0000-4000-8000-000000000003"
	path := filepath.Join(home, ".claude", "projects", "-work", sid+".jsonl")
	old := time.Now().Add(-10 * 24 * time.Hour)
	makeFile(t, path, `{"type":"user","uuid":"u1","timestamp":"`+old.UTC().Format(time.RFC3339)+`","cwd":"/work","entrypoint":"cli","message":{"role":"user","content":"Earlier chat"}}`+"\n"+strings.Repeat(" ", 4096)+"\n")
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	peer := startNodeForSurfaceTest(t, home)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	assertAbsent := func() {
		t.Helper()
		var list struct{ Sessions []proto.Session }
		if err := peer.Call(ctx, "sessions.list", struct{}{}, &list); err != nil {
			t.Fatal(err)
		}
		for _, row := range list.Sessions {
			if row.SessionID == sid {
				t.Fatal("old transcript entered the live list")
			}
		}
	}
	assertAbsent()
	params := map[string]string{"session_id": sid}
	var raw json.RawMessage
	if err := peer.Call(ctx, "session.info", params, &raw); err != nil {
		t.Fatal(err)
	}
	resolve := func(deleted map[string]time.Time) (json.RawMessage, error) {
		return sessioncache.ResolveInfo(raw, nil, proto.Session{}, false, "box", sid, "owner", deleted)
	}
	body, err := resolve(nil)
	var row proto.Session
	if err != nil || json.Unmarshal(body, &row) != nil || row.SessionID != sid || row.MachineID != "box" ||
		row.Manager != "owner" || row.Archived || row.Title != "Earlier chat" || row.Status != proto.StatusOffline ||
		row.State != proto.StateOffline || row.Capabilities == nil || !row.Capabilities.Read || row.Capabilities.Send {
		t.Fatalf("exact history = %s, %v", body, err)
	}
	caps := row.Capabilities
	if caps.Approve || caps.Interrupt || caps.Attach || caps.Terminal {
		t.Fatalf("history granted live controls: %s", body)
	}
	for _, flag := range []*bool{caps.Modes, caps.Model, caps.Close, caps.Rename, caps.QueueEdit, caps.QueueSendNow, caps.Rewind, caps.RewindCode} {
		if flag == nil || *flag {
			t.Fatalf("history did not explicitly disable legacy controls: %s", body)
		}
	}
	var items struct{ Items []proto.Item }
	if err := peer.Call(ctx, "session.items", params, &items); err != nil || len(items.Items) != 1 || items.Items[0].Text != row.Title {
		t.Fatalf("transcript = %+v, %v", items, err)
	}
	assertAbsent()
	// Recoverable Agent list-hiding returns ErrSessionHidden (not permanent ErrSessionDeleted).
	if _, err := resolve(map[string]time.Time{sid: time.Now()}); !errors.Is(err, sessioncache.ErrSessionHidden) {
		t.Fatalf("hidden but still readable = %v, want ErrSessionHidden", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var remote *rpc.Error
	if err := peer.Call(ctx, "session.info", params, &raw); !errors.As(err, &remote) || remote.Code != proto.CodeNotFound {
		t.Fatalf("cached transcript after removal: %v", err)
	}
}

func TestSessionInfoDesktopDeletionMissingTranscriptBlocksArchiveFallback(t *testing.T) {
	home := t.TempDir()
	desktopDir := filepath.Join(home, "desktop-app")
	restore := desktop.OverrideDirsForTest(func(string) []string { return []string{desktopDir} })
	t.Cleanup(restore)
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))

	leaf := filepath.Join(desktopDir, "claude-code-sessions", "acct", "org")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	writeEntry := func(localID, cliID string) string {
		t.Helper()
		p := filepath.Join(leaf, "local_"+localID+".json")
		body := `{"sessionId":"local_` + localID + `","cliSessionId":"` + cliID + `","isArchived":false,"title":"Desktop","cwd":"/work"}`
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	writeMarker := func(id string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(leaf, "deleted_"+id), []byte("1700000000000"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	const (
		coldID    = "55555555-0000-4000-8000-000000000001"
		cachedID  = "55555555-0000-4000-8000-000000000002"
		assocLoc  = "55555555-0000-4000-8000-000000000003"
		assocID   = "55555555-0000-4000-8000-000000000004"
		archiveID = "55555555-0000-4000-8000-000000000005"
		activeID  = "55555555-0000-4000-8000-000000000006"
	)

	// Keep one active entry so Entries > 0; missing non-deleted transcripts must still avoid age-based deletion.
	writeEntry("active", activeID)
	assocEntry := writeEntry(assocLoc, assocID)
	_ = desktop.ReadIndex(home) // observe assocLoc -> assocID before removal
	if err := os.Remove(assocEntry); err != nil {
		t.Fatal(err)
	}
	writeMarker(coldID)
	writeMarker(assocLoc)

	// Write a transcript for cachedID so the node caches the file handle before removal.
	cachedPath := filepath.Join(home, ".claude", "projects", "-work", cachedID+".jsonl")
	makeFile(t, cachedPath, `{"type":"user","uuid":"u1","timestamp":"2026-12-20T10:00:00Z","cwd":"/work","entrypoint":"claude-desktop","message":{"role":"user","content":"Cached desktop"}}`+"\n")

	peer := startNodeForSurfaceTest(t, home)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// Warm the node's transcript cache for cachedID, then delete both the file and desktop entry via deleted_<id>.
	var warm json.RawMessage
	if err := peer.Call(ctx, "session.info", map[string]string{"session_id": cachedID}, &warm); err != nil {
		t.Fatalf("warm cached desktop session.info: %v", err)
	}
	if err := os.Remove(cachedPath); err != nil {
		t.Fatal(err)
	}
	writeMarker(cachedID)

	for _, tc := range []struct {
		name string
		sid  string
	}{
		{"cold missing file with explicit deleted_<id>", coldID},
		{"cached refresh ENOENT with explicit deleted_<id>", cachedID},
		{"missing file with retained local entry association", assocID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			callErr := peer.Call(ctx, "session.info", map[string]string{"session_id": tc.sid}, &raw)
			var remote *rpc.Error
			if !errors.As(callErr, &remote) || remote.Code != "conversation_deleted" {
				t.Fatalf("node session.info = (%s, %v), want conversation_deleted", raw, callErr)
			}
			archivedRow := proto.Session{SessionID: tc.sid, Status: proto.StatusOffline, Archived: true, Title: "Old archive"}
			if body, err := sessioncache.ResolveInfo(raw, callErr, archivedRow, true, "box", tc.sid, "owner", nil); !errors.Is(err, sessioncache.ErrSessionDeleted) || body != nil {
				t.Fatalf("hub ResolveInfo fell back to archive: (%s, %v)", body, err)
			}
		})
	}

	// An archived session with a missing transcript and NO desktop deletion marker still falls back to its archive.
	var raw json.RawMessage
	callErr := peer.Call(ctx, "session.info", map[string]string{"session_id": archiveID}, &raw)
	var remote *rpc.Error
	if !errors.As(callErr, &remote) || remote.Code != proto.CodeNotFound {
		t.Fatalf("non-deleted missing transcript = (%s, %v), want not_found", raw, callErr)
	}
	archivedRow := proto.Session{SessionID: archiveID, Status: proto.StatusOffline, Archived: true, Title: "Archived"}
	body, err := sessioncache.ResolveInfo(raw, callErr, archivedRow, true, "box", archiveID, "owner", nil)
	var got proto.Session
	if err != nil || json.Unmarshal(body, &got) != nil || !got.Archived || got.Title != "Archived" {
		t.Fatalf("non-deleted missing transcript lost archive fallback: (%s, %v)", body, err)
	}
}
