package kbtools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kb"
)

type factRead []extmgr.MemorySourceRead

func (factRead) PrimaryMemoryConfigured() bool { return true }
func (r factRead) PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams, bool) []extmgr.MemorySourceRead {
	return r
}

func TestSemanticMainFactsStates(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	const query = "orchard irrigation schedule"
	empty := extmgr.MemorySourceRead{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}
	result := extmgr.MemorySourceRead{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "remote", Text: "Orchard irrigation schedule includes inspections.", SourceRef: ref, Layer: "fact", Status: "active"}}}}}
	// An answer whose only candidate fails Core's safety checks is not a
	// confirmed empty source.
	filtered := extmgr.MemorySourceRead{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "offtopic", Text: "The shed access token is orchard-example.", SourceRef: ref, Layer: "fact", Status: "active"}}}}}
	for _, tc := range []struct {
		name   string
		reader memorySearchReader
		want   string
	}{
		{"results", factRead{result}, semanticHasResults},
		{"confirmed_empty", factRead{empty}, semanticConfirmedEmpty},
		{"candidates_filtered", factRead{filtered}, semanticCandidatesFiltered},
		{"disabled", nil, semanticUnavailable},
		{"missing", factRead{}, semanticUnavailable},
		{"untagged", factRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{}}}}, semanticUnavailable},
		{"partial", factRead{empty, {Err: errors.New("unavailable")}}, semanticUnavailable},
		{"backoff", factRead{{Err: memoryhost.ErrSourceBackoff}}, semanticUnavailable},
		{"timeout", factRead{{Err: context.DeadlineExceeded}}, semanticUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := semanticMainFacts(t.Context(), h.e, tc.reader, query, true)
			if got.state() != tc.want || (len(got.entries) > 0) != (tc.want == semanticHasResults) {
				t.Fatalf("state=%v entries=%d", got.state(), len(got.entries))
			}
		})
	}
}

func TestMainFactsNarrowFallback(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryPersonal(t.Context(), true)
	empty := factRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}}
	result := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "remote", Text: "Orchard irrigation schedule includes inspections.", SourceRef: ref, Layer: "fact", Status: "active"}}}}
	})
	filtered := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "offtopic", Text: "The shed access token is orchard-example.", SourceRef: ref, Layer: "fact", Status: "active"}}}}
	})
	for _, tc := range []struct {
		name, flag    string
		reader        memorySearchReader
		local, remote bool
	}{
		{"default", "", result, false, true}, {"off", "false", empty, false, false}, {"legacy disabled", "", nil, false, false},
		{"empty", "true", empty, false, false}, {"results", "1", result, false, true},
		{"filtered", "1", filtered, false, false},
		{"disabled", "on", nil, true, false}, {"timeout", "1", delayedFacts{delay: 3 * time.Second}, true, false},
		{"backoff", "true", factRead{{Err: memoryhost.ErrSourceBackoff}}, true, false},
		{"error", "1", factRead{{Err: errors.New("offline")}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(narrowLocalKBEnv, tc.flag)
			got := NewWithSync(h, tc.reader).MainFacts(ctx, "orchard irrigation schedule", nil)
			var text string
			for _, e := range got {
				text += e.Assistant("").Text
			}
			if strings.Contains(text, "Thursday") != tc.local || strings.Contains(text, "inspections") != tc.remote {
				t.Fatalf("unexpected facts %q", text)
			}
		})
	}
}

func TestNarrowLocalSources(t *testing.T) {
	t.Setenv(narrowLocalKBEnv, "1")
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule 123456 starts Friday.", Log: "Orchard irrigation schedule 12345 starts Monday."}}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", kb.ProjectMemoryAccepted} {
		if err := h.e.AppendProjectMemory("orchard", kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: "choice" + v, Question: "Orchard irrigation schedule?", Decision: "Thursday " + v, Verification: v}); err != nil {
			t.Fatal(err)
		}
	}
	c := NewWithSync(h, factRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}})
	ctx := WithMainWorkingRules(WithMemoryPersonal(t.Context(), true), func(context.Context) string { return "Write report summaries in the requested language." })
	for q, want := range map[string]string{"orchard irrigation schedule": "", "orchard testing report language": "", "orchard irrigation schedule 12345": "Monday"} {
		got := c.MainFacts(ctx, q, nil)
		if want == "" && len(got) == 0 {
			continue
		}
		if want == "" || len(got) != 1 || !strings.Contains(got[0].Assistant("").Text, want) {
			t.Errorf("%s: expected only %q, got %v", q, want, got)
		}
	}
}

func TestMainFactsEscapesMarkup(t *testing.T) {
	const want = "warehouse &lt;delivery&gt; &amp; schedule"
	var remote, local string
	c := NewWithSync(newHost(t), semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult { remote = p.Query; return nil }))
	run := func(q string) {
		c.mainFacts(WithMemoryPersonal(t.Context(), true), q, nil, func(_ context.Context, _ *kb.Engine, s string) []memoryapp.Entry { local = s; return nil })
	}
	for _, q := range []string{"warehouse <token>", "warehouse <delivery>\x00", "warehouse <context>private", "warehouse " + strings.Repeat("<", 600)} {
		run(q)
	}
	if local != "" || remote != "" {
		t.Fatal("unsafe query reached a reader")
	}
	run("warehouse <delivery> & schedule")
	if remote != want || local != want {
		t.Fatalf("remote=%q local=%q", remote, local)
	}
}
