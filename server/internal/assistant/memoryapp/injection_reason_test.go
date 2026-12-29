package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestMainFactsWithInjectionsZeroReasonsDoNotLeakText(t *testing.T) {
	e, ok, _ := FromWire(wire.MemoryEntry{
		ID: "secret-1", Text: "Authorization: Bearer supersecretvalue123456",
		SourceRef: "chats/c1/summary.md", Layer: "fact", Status: "active",
	})
	if !ok {
		t.Fatal("invalid entry")
	}
	e = e.AtSource("archive", true, true)

	var logs []string
	note := func(reason string) { logs = append(logs, reason) }
	_, sent, injected := MainFactsWithInjections([]Entry{e}, "en", memrecall.NewTurnDedup(), strings.ToLower, note)
	if len(sent) != 0 || len(injected) != 0 {
		t.Fatalf("sent=%d injected=%d", len(sent), len(injected))
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "content_rejected") {
		t.Fatalf("want one content_rejected reason log, got %v", logs)
	}
	if strings.Contains(strings.Join(logs, "\n"), "supersecretvalue123456") || strings.Contains(strings.Join(logs, "\n"), "Authorization") {
		t.Fatalf("reason log leaked content: %v", logs)
	}
}

func TestMainFactsWithInjectionsDedupReason(t *testing.T) {
	w := wire.MemoryEntry{ID: "dup-1", Text: "Same fact body", SourceRef: "project:atlas/memory.jsonl", Layer: "fact", Status: "active"}
	e, ok, _ := FromWire(w)
	if !ok {
		t.Fatal("invalid entry")
	}
	e = e.AtSource("archive", true, true)
	dedup := memrecall.NewTurnDedup()
	logs := []string{}
	note := func(reason string) { logs = append(logs, reason) }
	MainFactsWithInjections([]Entry{e}, "en", dedup, strings.ToLower)
	_, _, injected := MainFactsWithInjections([]Entry{e}, "en", dedup, strings.ToLower, note)
	if len(injected) != 0 || len(logs) != 1 || !strings.Contains(logs[0], "already_injected") {
		t.Fatalf("injected=%d logs=%v", len(injected), logs)
	}
}
