package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// writeOmpTranscript writes an omp session file with the title/session headers and the given JSONL entry lines,
// setting the file mtime to mod. All content is synthetic and sanitized.
func writeOmpTranscript(t *testing.T, sessionsDir, dir, id string, mod time.Time, entries []string) string {
	t.Helper()
	d := filepath.Join(sessionsDir, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	body := `{"type":"title","v":1,"title":"synthetic session"}` + "\n" +
		`{"type":"session","version":3,"id":"` + id + `","cwd":` + q("/synthetic/work") + `,"title":"synthetic session"}` + "\n" +
		strings.Join(entries, "\n") + "\n"
	p := filepath.Join(d, "2026-01-01T00-00-00-000Z_"+id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

const ompTestID = "01a10000-0000-7000-8000-000000000071"

// The pi-compatible entries map to Persona items with real persisted timestamps, canonical tool names and
// positional ids; a missing timestamp falls back to the stable file mtime, never the read moment.
func TestOmpTranscriptMappingAndTimestamps(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, home := herdrNode(t)
	sessions := ompSessionsDir(home)
	fileMod := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	entries := []string{
		`{"type":"message","timestamp":1704067200000,"message":{"role":"user","content":[{"type":"text","text":"synthetic first prompt"}]}}`,
		`{"type":"message","timestamp":"2024-01-02T03:04:05Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"synthetic reasoning"},{"type":"text","text":"synthetic answer"},{"type":"toolCall","id":"call-1","name":"read","arguments":{"path":"/synthetic/a.go"}}]}}`,
		`{"type":"message","timestamp":1704164645,"message":{"role":"toolResult","toolCallId":"call-1","isError":false,"content":[{"type":"text","text":"synthetic file contents"}]}}`,
		`{"type":"message","message":{"role":"bashExecution","id":"e1","command":"go test ./...","output":"ok","exitCode":0}}`,
		`{"type":"compaction"}`,
		`not json at all`,
	}
	writeOmpTranscript(t, sessions, "-w-transcript", ompTestID, fileMod, entries)

	s, ok := n.ompDiskAny(ompTestID)
	if !ok || s.Path == "" {
		t.Fatalf("ompDiskAny did not resolve the fixture: %+v ok=%v", s, ok)
	}
	items, lines, mtime, err := n.ompTranscriptCache().read(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !mtime.Equal(fileMod) || lines != 8 { // 2 header lines + 6 entry lines (the corrupt line counts)
		t.Fatalf("lines=%d mtime=%v want 8 / %v", lines, mtime, fileMod)
	}
	if len(items) < 8 {
		t.Fatalf("mapped %d items: %+v", len(items), items)
	}
	byID := map[string]proto.Item{}
	for _, it := range items {
		if it.TS.IsZero() {
			t.Fatalf("item %s has zero timestamp", it.ID)
		}
		byID[it.ID] = it
	}
	// First user text keeps the millisecond event time.
	var userText *proto.Item
	for i := range items {
		if items[i].Role == "user" && items[i].Kind == "text" && strings.Contains(items[i].Text, "first prompt") {
			userText = &items[i]
		}
	}
	if userText == nil || !userText.TS.Equal(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("user text timestamp not preserved: %+v", userText)
	}
	// ISO event time on the assistant line; thinking/text/tool_use share the line seq.
	var toolUse *proto.Item
	for i := range items {
		if items[i].Kind == "tool_use" && items[i].ToolUseID == "call-1" {
			toolUse = &items[i]
		}
	}
	if toolUse == nil || toolUse.ToolName != "Read" || toolUse.ToolUseID != "call-1" {
		t.Fatalf("tool call mapping wrong: %+v", toolUse)
	}
	if string(toolUse.ToolInput) != `{"path":"/synthetic/a.go"}` {
		t.Fatalf("tool input not preserved: %s", toolUse.ToolInput)
	}
	if toolUse.TS.Format(time.RFC3339) != "2024-01-02T03:04:05Z" {
		t.Fatalf("tool use timestamp %v", toolUse.TS)
	}
	// The tool result keeps its second-resolution event time.
	var result *proto.Item
	for i := range items {
		if items[i].Kind == "tool_result" && items[i].ToolUseID == "call-1" {
			result = &items[i]
		}
	}
	if result == nil || result.Text != "synthetic file contents" || result.TS.Unix() != 1704164645 {
		t.Fatalf("tool result mapping wrong: %+v", result)
	}
	// bashExecution becomes a Bash call plus its result.
	var bash *proto.Item
	for i := range items {
		if items[i].Kind == "tool_use" && items[i].ToolName == "Bash" {
			bash = &items[i]
		}
	}
	if bash == nil || !strings.Contains(string(bash.ToolInput), "go test ./...") {
		t.Fatalf("bash synthesis wrong: %+v", bash)
	}
	// The line without any timestamp inherits the stable file mtime.
	var bashResult *proto.Item
	for i := range items {
		if items[i].Kind == "tool_result" && strings.HasPrefix(items[i].ToolUseID, "bash-") {
			bashResult = &items[i]
		}
	}
	if bashResult == nil || !bashResult.TS.Equal(fileMod) {
		t.Fatalf("undated bash result should fall back to file mtime: %+v", bashResult)
	}
	// Compaction marker becomes a system notice.
	var compact *proto.Item
	for i := range items {
		if items[i].Kind == "notice" && strings.Contains(items[i].Text, "compact") {
			compact = &items[i]
		}
	}
	if compact == nil {
		t.Fatalf("compaction notice missing: %+v", items)
	}
	// Positional item lookup works.
	got, err := n.ompDiskItem(ompTestID, toolUse.ID)
	if err != nil || got.ID != toolUse.ID {
		t.Fatalf("ompDiskItem %s: %+v err=%v", toolUse.ID, got, err)
	}
}

// Forward paging with after_seq reads the whole transcript in 500-item pages with more_after, and the default
// tail page returns the newest limit items with has_more.
func TestOmpTranscriptPaging(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, home := herdrNode(t)
	sessions := ompSessionsDir(home)
	id := "01a10000-0000-7000-8000-000000000072"
	var entries []string
	for i := 0; i < 600; i++ {
		entries = append(entries, fmt.Sprintf(
			`{"type":"message","timestamp":"2026-06-01T00:00:%02dZ","message":{"role":"user","content":[{"type":"text","text":"synthetic message %d"}]}}`,
			i%60, i))
	}
	writeOmpTranscript(t, sessions, "-w-page", id, time.Now(), entries)

	first, err := n.ompDiskItemsPage(id, mustOmpJSON(t, map[string]any{"after_seq": 0}))
	if err != nil {
		t.Fatal(err)
	}
	firstItems := first["items"].([]proto.Item)
	if len(firstItems) != 500 || first["more_after"] != true {
		t.Fatalf("first forward page: %d items more_after=%v", len(firstItems), first["more_after"])
	}
	lastSeq := firstItems[len(firstItems)-1].Seq
	second, err := n.ompDiskItemsPage(id, mustOmpJSON(t, map[string]any{"after_seq": lastSeq}))
	if err != nil {
		t.Fatal(err)
	}
	secondItems := second["items"].([]proto.Item)
	if len(secondItems) != 100 || second["more_after"] != false {
		t.Fatalf("second forward page: %d items more_after=%v", len(secondItems), second["more_after"])
	}
	// No overlap and ascending seqs across the two pages.
	if secondItems[0].Seq <= lastSeq {
		t.Fatalf("second page did not advance after %d: first seq %d", lastSeq, secondItems[0].Seq)
	}

	// Default tail page: newest 80 items, has_more true.
	tail, err := n.ompDiskItemsPage(id, mustOmpJSON(t, map[string]any{}))
	if err != nil {
		t.Fatal(err)
	}
	tailItems := tail["items"].([]proto.Item)
	if len(tailItems) != 80 || tail["has_more"] != true {
		t.Fatalf("tail page: %d items has_more=%v", len(tailItems), tail["has_more"])
	}
	if tailItems[len(tailItems)-1].Text != "synthetic message 599" {
		t.Fatalf("tail page does not end at the newest message: %q", tailItems[len(tailItems)-1].Text)
	}
}

// A session older than the recent 7-day / 80-row scan is still resolved through the uncapped catalog and served
// over the real session.items RPC dispatch (the ompStopped gate uses the full index for read calls).
func TestOmpOldStoppedSessionReachableViaRPC(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, home := herdrNode(t)
	sessions := ompSessionsDir(home)
	oldMod := time.Now().Add(-30 * 24 * time.Hour)
	oldID := "01a10000-0000-7000-8000-000000000073"
	writeOmpTranscript(t, sessions, "-w-old", oldID, oldMod, []string{
		`{"type":"message","timestamp":"2026-05-01T10:00:00Z","message":{"role":"user","content":[{"type":"text","text":"synthetic old prompt"}]}}`,
	})
	// The recent scan must not list the 30-day-old file.
	for _, d := range n.ompSessions() {
		if d.ID == oldID {
			t.Fatal("the old session leaked into the bounded recent scan")
		}
	}
	if _, ok := n.ompSession(oldID); ok {
		t.Fatal("ompSession (recent lookup) found the aged-out session")
	}
	if _, ok := n.ompDiskAny(oldID); !ok {
		t.Fatal("the uncapped catalog did not resolve the old session")
	}
	res, err := request(t, n, "session.items", map[string]any{"session_id": oldID, "after_seq": 0})
	if err != nil {
		t.Fatalf("RPC session.items for old omp session: %v", err)
	}
	items, _ := res["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("old session items: %v", res["items"])
	}
	first := items[0].(map[string]any)
	if first["text"] != "synthetic old prompt" || first["ts"] != "2026-05-01T10:00:00Z" {
		t.Fatalf("old session item wrong: %+v", first)
	}
}

// sessions.history lists the uncapped omp catalog with the real mtime as ActiveAt and reports the omp source
// honored and complete; the window filters by that time.
func TestOmpHistoryViaSessionsHistory(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, home := herdrNode(t)
	sessions := ompSessionsDir(home)
	now := time.Now()
	recentID := "01a10000-0000-7000-8000-000000000074"
	oldID := "01a10000-0000-7000-8000-000000000075"
	writeOmpTranscript(t, sessions, "-w-hist-recent", recentID, now.Add(-time.Minute), nil)
	oldMod := now.Add(-40 * 24 * time.Hour)
	writeOmpTranscript(t, sessions, "-w-hist-old", oldID, oldMod, nil)

	since90 := now.Add(-90 * 24 * time.Hour).Format(time.RFC3339Nano)
	ans := historyCall(t, n, map[string]any{"since": since90, "limit": 200})
	rows := map[string]sessionhistory.Row{}
	for _, r := range ans.Rows {
		rows[r.Session.SessionID] = r
	}
	recent, ok := rows[recentID]
	if !ok || recent.Session.Agent != ompAgent || recent.Source != historySourceOmp {
		t.Fatalf("recent omp row missing or mislabeled: %+v ok=%v", recent, ok)
	}
	old, ok := rows[oldID]
	if !ok {
		t.Fatal("the 40-day-old omp session is absent from sessions.history (7-day cap regressed)")
	}
	if old.Session.Agent != ompAgent || old.Source != historySourceOmp || !old.ActiveAt.Equal(oldMod) {
		t.Fatalf("old omp row wrong: %+v", old)
	}
	var state *sessionhistory.SourceState
	for i := range ans.Sources {
		if ans.Sources[i].Source == historySourceOmp {
			state = &ans.Sources[i]
		}
	}
	if state == nil || !state.Honored || !state.Complete {
		t.Fatalf("omp source state not honored/complete: %+v", state)
	}

	// A one-day window excludes the 40-day-old session by its real active time.
	since1 := now.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	ans2 := historyCall(t, n, map[string]any{"since": since1, "limit": 200})
	for _, r := range ans2.Rows {
		if r.Session.SessionID == oldID {
			t.Fatal("old omp session inside a 1-day window")
		}
	}
}

func mustOmpJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
