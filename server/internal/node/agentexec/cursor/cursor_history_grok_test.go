package cursor

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func testCursorLine(role, text string) string {
	b, _ := json.Marshal(map[string]any{
		"role":    role,
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}},
	})
	return string(b)
}

func testWriteCursorChat(t *testing.T, root, native string, meta map[string]any, lines ...string) string {
	t.Helper()
	cwd, _ := meta["cwd"].(string)
	h := md5.Sum([]byte(cwd))
	ws := filepath.Join(root, "chats", hex.EncodeToString(h[:]), native)
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "store.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mb, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(ws, "meta.json"), mb, 0o600); err != nil {
		t.Fatal(err)
	}
	slug := strings.TrimLeft(cursorSlugReplacer.Replace(cwd), "-")
	tdir := filepath.Join(root, "projects", slug, "agent-transcripts", native)
	if err := os.MkdirAll(tdir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tdir, native+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testWriteGrokSession(t *testing.T, gRoot, slug, native string, meta map[string]any, lines ...string) string {
	t.Helper()
	if meta != nil {
		sdir := filepath.Join(gRoot, "sessions", native)
		if err := os.MkdirAll(sdir, 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(sdir, "meta.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(gRoot, "projects", slug, "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCursorPromptGrokEnvelope(t *testing.T) {
	for _, c := range []struct {
		in, text string
		ts       time.Time
	}{
		{
			"<user_info>\nOS: linux\n</user_info>\n<timestamp>Wednesday, Dec 16, 2026, 11:48 PM (UTC-5)</timestamp>\n<user_query>\nactual question\n</user_query>\n<system_reminder>note</system_reminder>",
			"actual question",
			time.Date(2026, 12, 17, 4, 48, 0, 0, time.UTC),
		},
		{
			"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC)</timestamp>\nplain body without tags",
			"plain body without tags",
			time.Date(2026, 12, 7, 6, 37, 0, 0, time.UTC),
		},
	} {
		text, ts := cursorPrompt(c.in)
		if text != c.text || !ts.Equal(c.ts) {
			t.Errorf("cursorPrompt(%q) = (%q, %v), want (%q, %v)", c.in, text, ts, c.text, c.ts)
		}
	}
}

func TestGrokHistoryScanMappingFallbackAndSubagents(t *testing.T) {
	home := t.TempDir()
	cRoot := filepath.Join(home, ".cursor")
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", cRoot)
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	realProj := filepath.Join(t.TempDir(), "my_project")
	if err := os.MkdirAll(realProj, 0o700); err != nil {
		t.Fatal(err)
	}
	realSlug := strings.TrimLeft(cursorSlugReplacer.Replace(realProj), "-")

	const (
		idFull     = "aaaaaaaa-1111-4111-8111-111111111111"
		idFallback = "bbbbbbbb-2222-4222-8222-222222222222"
		idNoCwd    = "cccccccc-3333-4333-8333-333333333333"
		idArchived = "dddddddd-4444-4444-8444-444444444444"
		idSub      = "eeeeeeee-5555-4555-8555-555555555555"
	)

	now := time.Now().Truncate(time.Millisecond)
	tsFull := now.Add(-10 * time.Minute)
	tsFallback := now.Add(-20 * time.Minute)
	tsNoCwd := now.Add(-30 * time.Minute)

	testWriteGrokSession(t, gRoot, "unused-slug", idFull, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idFull,
		"title":          "Grok Desktop Title",
		"workspacePaths": []string{"/work/grok-app", "/work/other"},
		"createdAtMs":    tsFull.Add(-time.Hour).UnixMilli(),
		"updatedAtMs":    tsFull.UnixMilli(),
		"isArchived":     false,
		"origin":         "desktop",
	}, testCursorLine("user", "<timestamp>Wednesday, Dec 16, 2026, 11:48 PM (UTC-5)</timestamp>\n<user_query>\nfirst grok prompt\n</user_query>"),
		testCursorLine("assistant", "grok reply"))

	subDir := filepath.Join(gRoot, "projects", "unused-slug", "agent-transcripts", idFull, "subagents", idSub)
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, idSub+".jsonl"), []byte(testCursorLine("user", "subagent prompt")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(subDir), idSub+".jsonl"), []byte(testCursorLine("user", "subagent flat")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	toolResultUser, _ := json.Marshal(map[string]any{
		"role": "user",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "tool output should not be title"},
			},
		},
	})
	mixedUser, _ := json.Marshal(map[string]any{
		"role": "user",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": "another tool result"},
				map[string]any{"type": "text", "text": "<user_info>OS: linux</user_info>\n<timestamp>Wednesday, Dec 16, 2026, 11:48 PM (UTC-5)</timestamp>\n<user_query>\nReal user question\n</user_query>"},
			},
		},
	})
	testWriteGrokSession(t, gRoot, realSlug, idFallback, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idFallback,
		"workspacePaths": []string{},
		"updatedAtMs":    tsFallback.UnixMilli(),
		"isArchived":     false,
	}, string(toolResultUser), string(mixedUser), testCursorLine("assistant", "done"))

	testWriteGrokSession(t, gRoot, "definitely-nonexistent-slug-xyz", idNoCwd, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idNoCwd,
		"title":          "No Cwd Session",
		"workspacePaths": []string{},
		"updatedAtMs":    tsNoCwd.UnixMilli(),
		"isArchived":     false,
	}, testCursorLine("user", "hello"))

	testWriteGrokSession(t, gRoot, "unused-slug", idArchived, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idArchived,
		"title":          "Archived Session",
		"workspacePaths": []string{"/work/archived"},
		"updatedAtMs":    now.Add(-5 * time.Minute).UnixMilli(),
		"isArchived":     true,
	}, testCursorLine("user", "archived"))

	var store HistoryStore
	chats := store.Chats(home)
	rows := make(map[string]proto.Session, len(chats))
	for _, ch := range chats {
		rows[ch.ID] = Row(ch)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 unarchived main grok sessions (no subagents, no archived), got %d: %+v", len(rows), rows)
	}

	rFull, ok := rows[EGrokIDPrefix+idFull]
	if !ok {
		t.Fatalf("missing grok-%s: %+v", idFull, rows)
	}
	if rFull.Title != "Grok Desktop Title" || rFull.Cwd != "/work/grok-app" || !rFull.UpdatedAt.Equal(tsFull) ||
		rFull.Agent != "cursor" || rFull.Capabilities == nil || !rFull.Capabilities.Read || rFull.Capabilities.Send {
		t.Fatalf("full grok row mismatch: %+v caps=%+v", rFull, rFull.Capabilities)
	}

	rFB, ok := rows[EGrokIDPrefix+idFallback]
	if !ok || rFB.Title != "Real user question" || rFB.Cwd != realProj {
		t.Fatalf("fallback row = %+v (ok=%v), want title='Real user question' cwd=%q", rFB, ok, realProj)
	}

	rNoCwd, ok := rows[EGrokIDPrefix+idNoCwd]
	if !ok || rNoCwd.Cwd != "" {
		t.Fatalf("no-cwd row = %+v (ok=%v), want empty cwd", rNoCwd, ok)
	}

	if _, hasSub := rows[EGrokIDPrefix+idSub]; hasSub {
		t.Fatal("subagent transcript must not be listed as a main session")
	}
	if _, hasArch := rows[EGrokIDPrefix+idArchived]; hasArch {
		t.Fatal("archived grok session must be excluded")
	}

	if !IsHistoryID(EGrokIDPrefix + idFallback) {
		t.Fatal("IsHistoryID should return true for grok-<uuid>")
	}
	ch, ok := store.Chat(home, EGrokIDPrefix+idFallback)
	if !ok {
		t.Fatal("HistoryStore.Chat missed grok fallback session")
	}
	snap, err := store.SnapshotAt(ch.ID, ch.ID, ch.Path)
	if err != nil {
		t.Fatalf("SnapshotAt(grok): %v", err)
	}
	page := ItemsOf(snap, json.RawMessage(`{"limit":10}`))
	items := page["items"].([]proto.Item)
	if len(items) != 2 || items[0].Role != "user" || items[0].Text != "Real user question" || items[1].Role != "assistant" || items[1].Text != "done" {
		t.Fatalf("grok items = %+v", items)
	}
}

func TestGrokHistoryDedupAcrossRoots(t *testing.T) {
	home := t.TempDir()
	cRoot := filepath.Join(home, ".cursor")
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", cRoot)
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	const (
		sharedUUID = "7925825c-1111-4111-8111-111111111111"
		legacyOnly = "7925825c-2222-4222-8222-222222222222"
		grokOnly   = "7925825c-3333-4333-8333-333333333333"
	)

	now := time.Now().Truncate(time.Millisecond)
	testWriteCursorChat(t, cRoot, sharedUUID, map[string]any{"cwd": "/legacy/shared", "hasConversation": true, "title": "Legacy Shared"},
		testCursorLine("user", "old prompt"))
	testWriteGrokSession(t, gRoot, "shared-slug", sharedUUID, map[string]any{
		"schemaVersion":  1,
		"sessionId":      sharedUUID,
		"title":          "Grok Shared",
		"workspacePaths": []string{"/grok/shared"},
		"updatedAtMs":    now.Add(-2 * time.Minute).UnixMilli(),
		"isArchived":     false,
	}, testCursorLine("user", "new prompt"))

	testWriteCursorChat(t, cRoot, legacyOnly, map[string]any{"cwd": "/legacy/only", "hasConversation": true, "title": "Legacy Only"},
		testCursorLine("user", "legacy prompt"))
	testWriteGrokSession(t, gRoot, "grok-only", grokOnly, map[string]any{
		"schemaVersion":  1,
		"sessionId":      grokOnly,
		"title":          "Grok Only",
		"workspacePaths": []string{"/grok/only"},
		"updatedAtMs":    now.Add(-time.Minute).UnixMilli(),
		"isArchived":     false,
	}, testCursorLine("user", "grok prompt"))

	var store HistoryStore
	rows := map[string]proto.Session{}
	for _, ch := range store.Chats(home) {
		rows[ch.ID] = Row(ch)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 deduplicated rows, got %d: %+v", len(rows), rows)
	}
	if _, hasOld := rows[IDPrefix+sharedUUID]; hasOld {
		t.Fatal("legacy cursor-cli row must be dropped when Grok has the same native UUID")
	}
	shared, ok := rows[EGrokIDPrefix+sharedUUID]
	if !ok || shared.Title != "Grok Shared" || shared.Cwd != "/grok/shared" {
		t.Fatalf("grok row must win for shared UUID: %+v", shared)
	}
	if _, ok := rows[IDPrefix+legacyOnly]; !ok {
		t.Fatal("legacy-only session should remain with cursor-cli- prefix")
	}
	if _, ok := rows[EGrokIDPrefix+grokOnly]; !ok {
		t.Fatal("grok-only session should appear with grok- prefix")
	}
}

func TestGrokHistoryWindowAndMaxTruncation(t *testing.T) {
	home := t.TempDir()
	cRoot := filepath.Join(home, ".cursor")
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", cRoot)
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	now := time.Now().Truncate(time.Millisecond)
	for i := 0; i < 50; i++ {
		uid := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		ts := now.Add(-time.Duration(i*2) * time.Minute)
		testWriteGrokSession(t, gRoot, "bulk-grok", uid, map[string]any{
			"schemaVersion":  1,
			"sessionId":      uid,
			"title":          fmt.Sprintf("grok-%02d", i),
			"workspacePaths": []string{"/work/bulk"},
			"updatedAtMs":    ts.UnixMilli(),
			"isArchived":     false,
		}, testCursorLine("user", "hi"))
	}
	for i := 0; i < 45; i++ {
		uid := fmt.Sprintf("20000000-0000-4000-8000-%012d", i)
		p := testWriteCursorChat(t, cRoot, uid, map[string]any{
			"cwd": "/work/legacy", "hasConversation": true, "title": fmt.Sprintf("legacy-%02d", i),
		}, testCursorLine("user", "hi"))
		ts := now.Add(-time.Duration(i*2+1) * time.Minute)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	const oldGrok = "30000000-0000-4000-8000-000000000001"
	testWriteGrokSession(t, gRoot, "old-grok", oldGrok, map[string]any{
		"schemaVersion":  1,
		"sessionId":      oldGrok,
		"title":          "Too Old Grok",
		"workspacePaths": []string{"/work/old"},
		"updatedAtMs":    now.Add(-(RecentDays + 2) * 24 * time.Hour).UnixMilli(),
		"isArchived":     false,
	}, testCursorLine("user", "ancient"))

	var store HistoryStore
	list := OfflineRows(store.Chats(home), nil, now)
	if len(list) != RecentMax {
		t.Fatalf("expected %d rows (truncated), got %d", RecentMax, len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i].UpdatedAt.After(list[i-1].UpdatedAt) {
			t.Fatalf("rows not sorted descending at %d: %v > %v", i, list[i].UpdatedAt, list[i-1].UpdatedAt)
		}
	}
	if list[0].SessionID != EGrokIDPrefix+"10000000-0000-4000-8000-000000000000" {
		t.Fatalf("newest row = %s, want grok-10000000-...-000000000000", list[0].SessionID)
	}
	if list[1].SessionID != IDPrefix+"20000000-0000-4000-8000-000000000000" {
		t.Fatalf("second newest row = %s, want cursor-cli-20000000-...-000000000000", list[1].SessionID)
	}
	for _, r := range list {
		if r.SessionID == EGrokIDPrefix+oldGrok {
			t.Fatal("session older than 7 days must be filtered out of live list")
		}
	}
	// The last CLI chat missed the row cap and the Grok chat missed the age window.
	for _, id := range []string{IDPrefix + "20000000-0000-4000-8000-000000000044", EGrokIDPrefix + oldGrok} {
		ch, ok := store.Chat(home, id)
		info, err := store.Info(ch, ok)
		if err != nil || info.HistoryUnavailable || info.TranscriptPath != ch.Path ||
			info.SessionID != id || info.Title != ch.Title || info.LastActivity != ch.Modified {
			t.Fatalf("unlisted chat %s: %v, %v", id, info, err)
		}
		if err := os.Remove(ch.Path); err != nil {
			t.Fatal(err)
		}
		var remote *rpc.Error
		if info, err := store.Info(ch, ok); info != nil || !errors.As(err, &remote) || remote.Code != codeNotFound {
			t.Fatalf("cached chat %s after file removal = (%v, %v), want not_found", id, info, err)
		}
	}
}

func TestCursorInfoErrorClassification(t *testing.T) {
	home := t.TempDir()
	cRoot := filepath.Join(home, ".cursor")
	const (
		permUID  = "40000000-0000-4000-8000-000000000001"
		dirUID   = "40000000-0000-4000-8000-000000000002"
		largeUID = "40000000-0000-4000-8000-000000000003"
	)
	permPath := testWriteCursorChat(t, cRoot, permUID, map[string]any{"cwd": "/work/perm", "hasConversation": true, "title": "Perm"}, testCursorLine("user", "hi"))
	dirPath := testWriteCursorChat(t, cRoot, dirUID, map[string]any{"cwd": "/work/dir", "hasConversation": true, "title": "Dir"}, testCursorLine("user", "hi"))
	largePath := testWriteCursorChat(t, cRoot, largeUID, map[string]any{"cwd": "/work/large", "hasConversation": true, "title": "Large"}, testCursorLine("user", "hi"))

	var store HistoryStore
	// History disabled / missing index entry -> not_found.
	var remote *rpc.Error
	if info, err := store.Info(Chat{}, false); info != nil || !errors.As(err, &remote) || remote.Code != codeNotFound {
		t.Fatalf("disabled history = (%v, %v), want not_found", info, err)
	}

	// Permission failure after index hit must NOT be reported as not_found.
	permCh, ok := store.Chat(home, IDPrefix+permUID)
	if !ok {
		t.Fatal("expected perm chat in index")
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(permPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(permPath, 0o600) })
		remote = nil
		if info, err := store.Info(permCh, true); info != nil || !errors.Is(err, os.ErrPermission) || (errors.As(err, &remote) && remote.Code == codeNotFound) {
			t.Fatalf("permission failure = (%v, %v), want permission error (not not_found)", info, err)
		}
	}

	// Non-regular file (directory at transcript path) must NOT be reported as not_found.
	dirCh, ok := store.Chat(home, IDPrefix+dirUID)
	if !ok {
		t.Fatal("expected dir chat in index")
	}
	if err := os.Remove(dirPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	remote = nil
	if info, err := store.Info(dirCh, true); info != nil || err == nil || (errors.As(err, &remote) && remote.Code == codeNotFound) {
		t.Fatalf("non-regular file = (%v, %v), want read error (not not_found)", info, err)
	}

	// Oversized file -> transcript_too_large (not not_found).
	largeCh, ok := store.Chat(home, IDPrefix+largeUID)
	if !ok {
		t.Fatal("expected large chat in index")
	}
	if err := os.Truncate(largePath, cursorTranscriptMax+1); err != nil {
		t.Fatal(err)
	}
	remote = nil
	if info, err := store.Info(largeCh, true); info != nil || !errors.As(err, &remote) || remote.Code != "transcript_too_large" {
		t.Fatalf("oversized transcript = (%v, %v), want transcript_too_large", info, err)
	}
}

func TestCursorAndGrokColdScanAndRescanErrors(t *testing.T) {
	assertNotNotFound := func(t *testing.T, err error, label string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error, got nil", label)
		}
		var remote *rpc.Error
		if errors.As(err, &remote) && remote.Code == codeNotFound {
			t.Fatalf("%s: downgraded scan error to not_found: %v", label, err)
		}
	}
	assertTooLarge := func(t *testing.T, err error, label string) {
		t.Helper()
		var remote *rpc.Error
		if !errors.As(err, &remote) || remote.Code != "transcript_too_large" {
			t.Fatalf("%s: got %v, want transcript_too_large", label, err)
		}
	}

	t.Run("cold_scan_before_first_index", func(t *testing.T) {
		home := t.TempDir()
		cRoot := filepath.Join(home, ".cursor")
		gRoot := filepath.Join(t.TempDir(), "grok-daemon")
		t.Setenv("PERSONA_CURSOR_HOME", cRoot)
		t.Setenv("PERSONA_GROK_HOME", gRoot)

		const (
			curLargeUID = "50000000-0000-4000-8000-000000000001"
			curDirUID   = "50000000-0000-4000-8000-000000000002"
			curFlatUID  = "50000000-0000-4000-8000-000000000003"
			grokLargeID = "60000000-0000-4000-8000-000000000001"
			grokDirID   = "60000000-0000-4000-8000-000000000002"
			grokFlatID  = "60000000-0000-4000-8000-000000000003"
		)

		curLargePath := testWriteCursorChat(t, cRoot, curLargeUID, map[string]any{"cwd": "/work/cl", "hasConversation": true, "title": "CurLarge"}, testCursorLine("user", "hi"))
		if err := os.Truncate(curLargePath, cursorTranscriptMax+1); err != nil {
			t.Fatal(err)
		}
		curDirPath := testWriteCursorChat(t, cRoot, curDirUID, map[string]any{"cwd": "/work/cd", "hasConversation": true, "title": "CurDir"}, testCursorLine("user", "hi"))
		if err := os.Remove(curDirPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(curDirPath, 0o700); err != nil {
			t.Fatal(err)
		}
		// Flat <uuid>.jsonl replaced by a directory before first scan.
		curFlatPath := testWriteCursorChat(t, cRoot, curFlatUID, map[string]any{"cwd": "/work/cf", "hasConversation": true, "title": "CurFlat"}, testCursorLine("user", "hi"))
		if err := os.RemoveAll(filepath.Dir(curFlatPath)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(filepath.Dir(filepath.Dir(curFlatPath)), curFlatUID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}

		grokLargePath := testWriteGrokSession(t, gRoot, "slug-gl", grokLargeID, map[string]any{"schemaVersion": 1, "sessionId": grokLargeID, "title": "GL"}, testCursorLine("user", "hi"))
		if err := os.Truncate(grokLargePath, cursorTranscriptMax+1); err != nil {
			t.Fatal(err)
		}
		grokDirPath := testWriteGrokSession(t, gRoot, "slug-gd", grokDirID, map[string]any{"schemaVersion": 1, "sessionId": grokDirID, "title": "GD"}, testCursorLine("user", "hi"))
		if err := os.Remove(grokDirPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(grokDirPath, 0o700); err != nil {
			t.Fatal(err)
		}
		grokFlatDir := filepath.Join(gRoot, "projects", "slug-gf", "agent-transcripts", grokFlatID+".jsonl")
		if err := os.MkdirAll(grokFlatDir, 0o700); err != nil {
			t.Fatal(err)
		}

		var store HistoryStore // cold store: never scanned yet
		if chats := store.Chats(home); len(chats) != 0 {
			t.Fatalf("broken transcripts must stay out of Chats list, got %+v", chats)
		}
		for _, id := range []string{IDPrefix + curLargeUID, EGrokIDPrefix + grokLargeID} {
			if !store.Handles(home, id) {
				t.Fatalf("cold Handles(%s) = false, want true", id)
			}
			_, err := store.InfoLookup(home, id, true)
			assertTooLarge(t, err, "cold InfoLookup("+id+")")
			_, err = store.SnapshotLookup(home, id, true)
			assertTooLarge(t, err, "cold SnapshotLookup("+id+")")
		}
		for _, id := range []string{IDPrefix + curDirUID, IDPrefix + curFlatUID, EGrokIDPrefix + grokDirID, EGrokIDPrefix + grokFlatID} {
			if !store.Handles(home, id) {
				t.Fatalf("cold Handles(%s) = false, want true", id)
			}
			_, err := store.InfoLookup(home, id, true)
			assertNotNotFound(t, err, "cold InfoLookup("+id+")")
			_, err = store.SnapshotLookup(home, id, true)
			assertNotNotFound(t, err, "cold SnapshotLookup("+id+")")
		}
		// Genuinely missing ID still returns not_found.
		missingID := IDPrefix + "50000000-0000-4000-8000-999999999999"
		if store.Handles(home, missingID) {
			t.Fatalf("missing ID unexpectedly handled")
		}
		var remote *rpc.Error
		if _, err := store.InfoLookup(home, missingID, true); !errors.As(err, &remote) || remote.Code != codeNotFound {
			t.Fatalf("missing ID = %v, want not_found", err)
		}
	})

	t.Run("rescan_after_cache_expiry", func(t *testing.T) {
		home := t.TempDir()
		cRoot := filepath.Join(home, ".cursor")
		gRoot := filepath.Join(t.TempDir(), "grok-daemon")
		t.Setenv("PERSONA_CURSOR_HOME", cRoot)
		t.Setenv("PERSONA_GROK_HOME", gRoot)

		const (
			curUID  = "70000000-0000-4000-8000-000000000001"
			grokUID = "80000000-0000-4000-8000-000000000001"
			permUID = "80000000-0000-4000-8000-000000000002"
		)
		curPath := testWriteCursorChat(t, cRoot, curUID, map[string]any{"cwd": "/work/rc", "hasConversation": true, "title": "RC"}, testCursorLine("user", "hi"))
		grokPath := testWriteGrokSession(t, gRoot, "slug-rg", grokUID, map[string]any{"schemaVersion": 1, "sessionId": grokUID, "title": "RG"}, testCursorLine("user", "hi"))
		testWriteGrokSession(t, gRoot, "slug-rp", permUID, map[string]any{"schemaVersion": 1, "sessionId": permUID, "title": "RP"}, testCursorLine("user", "hi"))

		var store HistoryStore
		if len(store.Chats(home)) != 3 {
			t.Fatalf("initial scan expected 3 chats, got %d", len(store.Chats(home)))
		}
		// Mutate after warm scan: Cursor becomes oversized, Grok becomes non-regular directory, then force rescan.
		if err := os.Truncate(curPath, cursorTranscriptMax+1); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(grokPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(grokPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() != 0 {
			metaPath := filepath.Join(gRoot, "sessions", permUID, "meta.json")
			if err := os.Chmod(metaPath, 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(metaPath, 0o600) })
		}

		store.ResetScanTime()

		if !store.Handles(home, IDPrefix+curUID) {
			t.Fatal("rescan Handles(cursor oversized) = false, want true")
		}
		_, err := store.InfoLookup(home, IDPrefix+curUID, true)
		assertTooLarge(t, err, "rescan Cursor oversized")

		if !store.Handles(home, EGrokIDPrefix+grokUID) {
			t.Fatal("rescan Handles(grok dir) = false, want true")
		}
		_, err = store.InfoLookup(home, EGrokIDPrefix+grokUID, true)
		assertNotNotFound(t, err, "rescan Grok non-regular")

		if os.Geteuid() != 0 {
			if !store.Handles(home, EGrokIDPrefix+permUID) {
				t.Fatal("rescan Handles(grok unreadable meta) = false, want true")
			}
			_, err = store.InfoLookup(home, EGrokIDPrefix+permUID, true)
			if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("rescan Grok unreadable meta = %v, want os.ErrPermission", err)
			}
		}
	})
}

func TestCursorAndGrokLookupCaseNormalization(t *testing.T) {
	home := t.TempDir()
	cRoot := filepath.Join(home, ".cursor")
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", cRoot)
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	const (
		curOKLower    = "a0000000-0000-4000-8000-00000000abcd"
		curOKUpper    = "A0000000-0000-4000-8000-00000000ABCD"
		curOKMixed    = "a0000000-0000-4000-8000-00000000AbCd"
		curLargeLower = "b0000000-0000-4000-8000-00000000beef"
		curLargeUpper = "B0000000-0000-4000-8000-00000000BEEF"
		grokOKLower   = "c0000000-0000-4000-8000-00000000cafe"
		grokOKUpper   = "C0000000-0000-4000-8000-00000000CAFE"
		grokOKMixed   = "C0000000-0000-4000-8000-00000000CaFe"
		grokDirLower  = "d0000000-0000-4000-8000-00000000dead"
		grokDirUpper  = "D0000000-0000-4000-8000-00000000DEAD"
	)

	if got := ECursorSessionID(curOKUpper); got != IDPrefix+curOKLower {
		t.Fatalf("cursorSessionID(%q) = %q, want %q", curOKUpper, got, IDPrefix+curOKLower)
	}
	if got := ECursorSessionID(curOKMixed); got != IDPrefix+curOKLower {
		t.Fatalf("cursorSessionID(%q) = %q, want %q", curOKMixed, got, IDPrefix+curOKLower)
	}

	// Write uppercase UUID filenames on disk: scan normalizes them to canonical lowercase IDs.
	testWriteCursorChat(t, cRoot, curOKUpper, map[string]any{"cwd": "/work/ok", "hasConversation": true, "title": "Cursor OK"}, testCursorLine("user", "hello cursor"))
	curLargePath := testWriteCursorChat(t, cRoot, curLargeUpper, map[string]any{"cwd": "/work/lg", "hasConversation": true, "title": "Cursor Large"}, testCursorLine("user", "big"))
	if err := os.Truncate(curLargePath, cursorTranscriptMax+1); err != nil {
		t.Fatal(err)
	}
	testWriteGrokSession(t, gRoot, "slug-ok", grokOKUpper, map[string]any{"schemaVersion": 1, "sessionId": grokOKUpper, "title": "Grok OK"}, testCursorLine("user", "hello grok"))
	grokDirPath := testWriteGrokSession(t, gRoot, "slug-dir", grokDirUpper, map[string]any{"schemaVersion": 1, "sessionId": grokDirUpper, "title": "Grok Dir"}, testCursorLine("user", "dir"))
	if err := os.Remove(grokDirPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(grokDirPath, 0o700); err != nil {
		t.Fatal(err)
	}

	var store HistoryStore
	// Canonical lowercase IDs resolve the scanned uppercase-filename transcripts and preserve scan errors.
	ch, ok, err := store.Lookup(home, IDPrefix+curOKLower)
	if err != nil || !ok || ch.ID != IDPrefix+curOKLower {
		t.Fatalf("Lookup(%q) = (%+v, %v, %v), want id=%q", IDPrefix+curOKLower, ch, ok, err, IDPrefix+curOKLower)
	}
	if !store.Handles(home, IDPrefix+curOKLower) {
		t.Fatalf("Handles(%q) = false, want true", IDPrefix+curOKLower)
	}
	if info, err := store.InfoLookup(home, IDPrefix+curOKLower, true); err != nil || info == nil || info.Title != "Cursor OK" {
		t.Fatalf("InfoLookup(%q) = (%+v, %v), want Cursor OK", IDPrefix+curOKLower, info, err)
	}
	if snap, err := store.SnapshotLookup(home, IDPrefix+curOKLower, true); err != nil || snap == nil || len(snap.Items()) == 0 {
		t.Fatalf("SnapshotLookup(%q) = (%+v, %v), want non-empty items", IDPrefix+curOKLower, snap, err)
	}

	ch, ok, err = store.Lookup(home, EGrokIDPrefix+grokOKLower)
	if err != nil || !ok || ch.ID != EGrokIDPrefix+grokOKLower {
		t.Fatalf("Lookup(%q) = (%+v, %v, %v), want id=%q", EGrokIDPrefix+grokOKLower, ch, ok, err, EGrokIDPrefix+grokOKLower)
	}
	if info, err := store.InfoLookup(home, EGrokIDPrefix+grokOKLower, true); err != nil || info == nil || info.Title != "Grok OK" {
		t.Fatalf("InfoLookup(%q) = (%+v, %v), want Grok OK", EGrokIDPrefix+grokOKLower, info, err)
	}

	if !store.Handles(home, IDPrefix+curLargeLower) {
		t.Fatalf("Handles(%q) = false, want true", IDPrefix+curLargeLower)
	}
	var remote *rpc.Error
	if _, err := store.InfoLookup(home, IDPrefix+curLargeLower, true); !errors.As(err, &remote) || remote.Code != "transcript_too_large" {
		t.Fatalf("InfoLookup(%q) = %v, want transcript_too_large", IDPrefix+curLargeLower, err)
	}
	remote = nil
	if _, err := store.SnapshotLookup(home, IDPrefix+curLargeLower, true); !errors.As(err, &remote) || remote.Code != "transcript_too_large" {
		t.Fatalf("SnapshotLookup(%q) = %v, want transcript_too_large", IDPrefix+curLargeLower, err)
	}

	if !store.Handles(home, EGrokIDPrefix+grokDirLower) {
		t.Fatalf("Handles(%q) = false, want true", EGrokIDPrefix+grokDirLower)
	}
	remote = nil
	if _, err := store.InfoLookup(home, EGrokIDPrefix+grokDirLower, true); err == nil || (errors.As(err, &remote) && remote.Code == codeNotFound) {
		t.Fatalf("InfoLookup(%q) = %v, want non-not_found scan error", EGrokIDPrefix+grokDirLower, err)
	}

	// Non-canonical uppercase/mixed-case wire IDs are never folded on lookup so hub deletion checks stay case-aligned.
	for _, nonCanonical := range []string{
		IDPrefix + curOKUpper,
		IDPrefix + curOKMixed,
		IDPrefix + curLargeUpper,
		EGrokIDPrefix + grokOKUpper,
		EGrokIDPrefix + grokOKMixed,
		EGrokIDPrefix + grokDirUpper,
	} {
		if gotCh, gotOK, gotErr := store.Lookup(home, nonCanonical); gotOK || gotErr != nil || gotCh.ID != "" {
			t.Fatalf("Lookup(%q) = (%+v, %v, %v), want (zero, false, nil)", nonCanonical, gotCh, gotOK, gotErr)
		}
		if store.Handles(home, nonCanonical) {
			t.Fatalf("Handles(%q) = true, want false", nonCanonical)
		}
		remote = nil
		if _, err := store.InfoLookup(home, nonCanonical, true); !errors.As(err, &remote) || remote.Code != codeNotFound {
			t.Fatalf("InfoLookup(%q) = %v, want not_found", nonCanonical, err)
		}
		remote = nil
		if _, err := store.SnapshotLookup(home, nonCanonical, true); !errors.As(err, &remote) || remote.Code != codeNotFound {
			t.Fatalf("SnapshotLookup(%q) = %v, want not_found", nonCanonical, err)
		}
	}
}
