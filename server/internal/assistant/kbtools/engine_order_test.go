package kbtools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/kb"
)

func enginePage(texts ...string) semanticReadFunc {
	return func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		page := wire.MemoryEntriesResult{Tagged: true}
		for i, text := range texts {
			page.Entries = append(page.Entries, wire.MemoryEntry{ID: string(rune('a' + i)), Text: text, SourceRef: "external:notes.md", Layer: "fact", Status: "active", Rank: 1000 - i})
		}
		return []wire.MemoryEntriesResult{page}
	}
}

func TestMainFactsTrustsTheEngine(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule notes are blocked.", Log: "Orchard irrigation schedule had no result."}}); err != nil {
		t.Fatal(err)
	}
	decision := kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: "choice", Question: "Orchard irrigation schedule?", Decision: "Thursday", Verification: kb.ProjectMemoryAccepted}
	if err := h.e.AppendProjectMemory("orchard", decision); err != nil {
		t.Fatal(err)
	}
	const query = "orchard irrigation schedule"
	read := func(r memorySearchReader) string {
		var texts []string
		for _, e := range NewWithSync(h, r).MainFacts(WithMemoryPersonal(t.Context(), true), query, nil) {
			texts = append(texts, e.Assistant("").Text)
		}
		return strings.Join(texts, "|")
	}
	// None of these share a word with the question, and one is a credential.
	got := read(enginePage("Turn the red lever.", "The shed access token is example.", "Rowan has the keys.", "It takes two people."))
	want := []string{"Turn the red lever.", "Rowan has the keys.", "It takes two people."}
	at := -1
	for _, text := range want {
		next := strings.Index(got, text)
		if next <= at {
			t.Fatalf("%q missing or out of order in %q", text, got)
		}
		at = next
	}
	if strings.Contains(got, "token") {
		t.Fatalf("credential delivered: %q", got)
	}
	for name, r := range map[string]memorySearchReader{"results": enginePage("Turn the red lever."), "empty": enginePage()} {
		if got := read(r); strings.Contains(got, "blocked") || strings.Contains(got, "no result") || strings.Contains(got, "Thursday") {
			t.Errorf("engine %s: %q", name, got)
		}
	}
	var many []string
	for i := range 20 {
		many = append(many, "Row "+strings.Repeat("x", i+1)+".")
	}
	if got := strings.Split(read(enginePage(many...)), "|"); len(got) != len(many) {
		t.Errorf("kept %d of %d engine results", len(got), len(many))
	}
	if got := read(factRead{{Err: errors.New("offline")}}); !strings.Contains(got, "blocked") {
		t.Errorf("no local fallback while the engine is down: %q", got)
	}
}

func TestFollowupSearchesItsOwnWords(t *testing.T) {
	const query = "阀门第二次漏水之后怎么换密封圈" // i18n-ignore: query fixture
	for _, tc := range []struct {
		name  string
		turns []string
		reads int
	}{
		{"unrelated turns", []string{"Atlas routing", "ok"}, 1},
		{"long earlier turn", []string{strings.Repeat("Orchard irrigation notes. ", 30)}, 1},
		{"credential in the window", []string{"the access token", "ok"}, 1},
	} {
		reads := 0
		r := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
			reads++
			if p.Query != query {
				t.Errorf("%s: searched %q", tc.name, p.Query)
			}
			return nil
		})
		NewWithSync(newHost(t), r).MainFacts(WithMemoryPersonal(t.Context(), true), query, nil, func(context.Context) []string { return tc.turns })
		if reads != tc.reads {
			t.Errorf("%s: %d reads, want %d", tc.name, reads, tc.reads)
		}
	}
}
