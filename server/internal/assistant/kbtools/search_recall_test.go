package kbtools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type semanticReadFunc func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult

func (semanticReadFunc) PrimaryMemoryConfigured() bool { return true }
func (f semanticReadFunc) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, params wire.MemoryEntriesParams, includeAssistantOnly bool) []extmgr.MemorySourceRead {
	return []extmgr.MemorySourceRead{{Extension: "example-memory", Contribution: "memory", Dataset: "notes", SceneMatched: true, Pages: f(params, includeAssistantOnly)}}
}

type semanticMemoryReader struct{ chatRef string }

func (semanticMemoryReader) PrimaryMemoryConfigured() bool { return true }
func (r semanticMemoryReader) PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams, bool) []extmgr.MemorySourceRead {
	return []extmgr.MemorySourceRead{{Extension: "hindsight-memory", Contribution: "memory", Dataset: "notes", SceneMatched: true,
		Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "semantic-1", Text: "Hindsight semantic result", SourceRef: "docs/semantic.json", Status: "active"},
			{ID: "semantic-hex", Text: "Hindsight semantic digest result", SourceRef: r.chatRef, Status: "active"},
			{ID: "semantic-legacy", Text: "Hindsight semantic legacy note result", SourceRef: "external:memory-notes.md", Status: "active"},
			{ID: "semantic-remember", Text: "Hindsight semantic remember result", SourceRef: "remember-remember-0123456789abcdef01234567", Status: "active"},
			{ID: "semantic-backfill", Text: "Hindsight semantic topic result", SourceRef: "entity:topics:memory-lab", Status: "active"},
		}}}}}
}

func TestKBSearchIncludesPrimarySemanticResults(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	_, ref := archiveSemanticChat(t, h)
	reader := semanticReadFunc(func(_ wire.MemoryEntriesParams, includeAssistantOnly bool) []wire.MemoryEntriesResult {
		if !includeAssistantOnly {
			return nil
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "chat", Text: "The warehouse sign-off arrived Tuesday.", SourceRef: ref, Status: "active"},
			{ID: "summary", Text: "The warehouse project has started field testing.", SourceRef: "project:warehouse", Status: "active"},
		}}}
	})
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	out, err := NewWithSync(h, reader).Tool(ctx, "kb_search", []byte(`{"query":"warehouse"}`))
	if err != nil {
		t.Fatal(err)
	}
	matches := semanticResults(t, out)
	if len(matches) != 2 || !strings.HasSuffix(string(matches[0].ID), "/chat") || !strings.HasSuffix(string(matches[1].ID), "/summary") {
		t.Fatalf("assistant-only chat and project summary did not reach search: %+v", matches)
	}
}

func TestKBSearchRequestsAssistantOnlyForKnownPersonalMain(t *testing.T) {
	for _, tc := range []struct {
		name        string
		caller      *kbrel.Caller
		personal    bool
		unmarked    bool
		outward     bool
		wantRead    bool
		wantPrivate bool
	}{
		{name: "main space", caller: &kbrel.Caller{Known: true}, personal: true, wantRead: true, wantPrivate: true},
		{name: "explicit main space", caller: &kbrel.Caller{Known: true, Space: "main"}, personal: true, wantRead: true, wantPrivate: true},
		{name: "other space", caller: &kbrel.Caller{Known: true, Space: "studio"}, personal: true, wantRead: true},
		{name: "unmarked personal permission", caller: &kbrel.Caller{Known: true}, unmarked: true, wantRead: true},
		{name: "missing caller", personal: true, wantRead: true},
		{name: "unknown caller", caller: &kbrel.Caller{}, personal: true},
		{name: "guest", caller: &kbrel.Caller{Known: true, Guest: true}, personal: true},
		{name: "outward", caller: &kbrel.Caller{Known: true}, personal: true, outward: true},
		{name: "personal memory denied", caller: &kbrel.Caller{Known: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.outward = tc.outward
			ctx, space := t.Context(), ""
			if tc.caller != nil {
				ctx = kbrel.WithCaller(ctx, *tc.caller)
				space = tc.caller.Space
			}
			if !tc.unmarked {
				ctx = WithMemoryPersonal(ctx, tc.personal)
			}
			calls := 0
			reader := semanticReadFunc(func(params wire.MemoryEntriesParams, includeAssistantOnly bool) []wire.MemoryEntriesResult {
				calls++
				if params.Query != "milestone" || params.Space != space || includeAssistantOnly != tc.wantPrivate {
					t.Fatalf("read has query %q, space %q, assistant-only %t, want milestone, %q, %t", params.Query, params.Space, includeAssistantOnly, space, tc.wantPrivate)
				}
				return nil
			})
			if _, err := NewWithSync(h, reader).Tool(ctx, "kb_search", []byte(`{"query":" milestone "}`)); err != nil {
				t.Fatal(err)
			}
			if (tc.wantRead && calls != 1) || (!tc.wantRead && calls != 0) {
				t.Fatalf("provider called %d times, want one call: %t", calls, tc.wantRead)
			}
		})
	}
}

func TestKBSearchPreservesCompleteSemanticResults(t *testing.T) {
	h := newHost(t)
	for _, id := range []string{"decision", "big", "sign-off", "duplicate", "old-rules"} {
		if err := h.e.Store.PutItem(&kb.Item{ID: id, Kind: kb.KindDoc, Source: "example"}); err != nil {
			t.Fatal(err)
		}
	}
	const second = "The warehouse sign-off arrived Tuesday."
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "decision", Text: strings.Repeat("Use the west gate. ", 26), Rank: 1000, SourceRef: "docs/decision.json", Status: "active"},
			{ID: "escaped", Text: strings.Repeat(`"`, 1600), Rank: 999, SourceRef: "docs/big.json", Status: "active"},
			{ID: "sign-off", Text: second, Rank: 998, SourceRef: "docs/sign-off.json", Status: "active"},
			{ID: "duplicate", Text: strings.ReplaceAll(strings.ToUpper(second), " ", "  "), Rank: 997, SourceRef: "docs/duplicate.json", Status: "active"},
			{ID: "old-rule", Text: strings.Repeat("Release procedure. ", 145), Rank: 996, Standing: true, SourceRef: "docs/old-rules.json", Status: "active"},
		}}}
	})
	out, err := NewWithSync(h, reader).Tool(t.Context(), "kb_search", []byte(`{"query":"release procedure"}`))
	if err != nil {
		t.Fatal(err)
	}
	matches := semanticResults(t, out)
	if len(matches) != 5 || !strings.HasSuffix(string(matches[0].ID), "/decision") ||
		!strings.HasSuffix(string(matches[1].ID), "/escaped") || !strings.HasSuffix(string(matches[2].ID), "/sign-off") ||
		!strings.HasSuffix(string(matches[3].ID), "/duplicate") || matches[4].Text != strings.TrimSpace(strings.Repeat("Release procedure. ", 145)) {
		t.Fatalf("semantic results changed: %+v", matches)
	}
}

func TestKBSearchSemanticKeepsSpaceAndSourcePermissions(t *testing.T) {
	h := newHost(t)
	for _, project := range []struct {
		id         string
		categories []string
	}{
		{id: "ordinary"},
		{id: "restricted", categories: []string{"health"}},
	} {
		if _, err := h.e.ApplyUser(kb.KindProject, project.id, kb.UserUpdate{SensitiveCategories: project.categories}); err != nil {
			t.Fatal(err)
		}
	}
	const space = "studio"
	reads := 0
	reader := semanticReadFunc(func(params wire.MemoryEntriesParams, includeAssistantOnly bool) []wire.MemoryEntriesResult {
		reads++
		if params.Space != space || includeAssistantOnly {
			t.Fatalf("provider queried in space %q with assistant-only %t, want %q with shared entries only", params.Space, includeAssistantOnly, space)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "other-space", Text: "Other space", SourceRef: "projects/ordinary/summary.md", OriginSpace: "outside", Status: "active"},
			{ID: "main-space", Text: "Main space", SourceRef: "projects/ordinary/summary.md", Status: "active"},
			{ID: "main-summary", Text: "Main summary ref marked as other space", SourceRef: "project:ordinary", OriginSpace: space, Status: "active"},
			{ID: "sensitive-path", Text: "Sensitive source path", SourceRef: "projects/restricted/summary.md", OriginSpace: space, Status: "active"},
			{ID: "sensitive-provider", Text: "Classified by provider", SourceRef: "projects/ordinary/summary.md", OriginSpace: space, Categories: []string{"health"}, Status: "active"},
			{ID: "wrong-kind", Text: "A document", SourceRef: "docs/ordinary.json", OriginSpace: space, Status: "active"},
			{ID: "allowed", Text: "Visible in this space", SourceRef: "projects/ordinary/summary.md", OriginSpace: space, Status: "active"},
		}}}
	})
	component := NewWithSync(h, reader)
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true, Space: space})
	args := []byte(`{"query":"studio notes","kind":"projects"}`)
	out, err := component.Tool(ctx, "kb_search", args)
	if err != nil {
		t.Fatal(err)
	}
	matches := semanticResults(t, out)
	if len(matches) != 1 || matches[0].Text != "Visible in this space" {
		t.Fatalf("semantic read crossed a permission boundary: %+v", matches)
	}
	for _, denied := range []context.Context{
		kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true, Space: space, Guest: true}),
		kbrel.WithCaller(t.Context(), kbrel.Caller{Space: space}),
		WithMemoryPersonal(ctx, false),
	} {
		out, err := component.Tool(denied, "kb_search", args)
		if err != nil || len(semanticResults(t, out)) != 0 {
			t.Fatalf("restricted caller received semantic results: %s, %v", out, err)
		}
	}
	if reads != 1 {
		t.Fatalf("restricted callers queried the memory provider: %d calls", reads)
	}
	if searchSourceNotSensitive(h.e, "project:restricted") || searchSourceNotSensitive(h.e, "project:missing") || !searchSourceNotSensitive(h.e, "project:ordinary") {
		t.Fatal("entity summary source ID did not resolve to the current project classification")
	}
}

func TestKBSearchBackfillChecksCurrentEntitySensitivity(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "backfill", Text: "Old project archive excerpt", SourceRef: "entity:projects:warehouse", Status: "active"},
		}}}
	})
	tool := NewWithSync(h, reader)
	args := []byte(`{"query":"archive excerpt","kind":"projects"}`)
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	out, err := tool.Tool(ctx, "kb_search", args)
	if err != nil || len(semanticResults(t, out)) != 1 {
		t.Fatalf("ordinary project backfill did not resolve: %s, %v", out, err)
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	out, err = tool.Tool(ctx, "kb_search", args)
	if err != nil || len(semanticResults(t, out)) != 0 {
		t.Fatalf("backfill exposed a project after classification: %s, %v", out, err)
	}
}

func semanticResults(t *testing.T, output string) []assistantwire.KBSemanticMatch {
	t.Helper()
	header, _, _ := strings.Cut(output, "\n")
	var parsed struct {
		Matches json.RawMessage `json:"semantic_results"`
	}
	if err := json.Unmarshal([]byte(header), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Matches) == 0 {
		return nil
	}
	var matches []assistantwire.KBSemanticMatch
	if err := json.Unmarshal(parsed.Matches, &matches); err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestKBSearchIncludesHindsightOpaqueSourceRefs(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	putRetainedEntities(t, h)
	out, err := NewWithSync(h, semanticMemoryReader{chatRef: ref}).Tool(t.Context(), "kb_search", []byte(`{"query":"semantic","limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Hindsight semantic digest result",
		"Hindsight semantic legacy note result",
		"Hindsight semantic remember result",
		"Hindsight semantic topic result",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("opaque SourceRef result %q missing: %s", want, out)
		}
	}
}

func TestKBSearchOpaqueSourceRefsKeepKindAndMessageFilters(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	putRetainedEntities(t, h)
	tool := NewWithSync(h, semanticMemoryReader{chatRef: ref})
	out, err := tool.Tool(t.Context(), "kb_search", []byte(`{"query":"semantic","kind":"topics","messages":false,"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hindsight semantic topic result") {
		t.Fatalf("topic opaque SourceRef missing: %s", out)
	}
	for _, unwanted := range []string{
		"Hindsight semantic digest result",
		"Hindsight semantic legacy note result",
		"Hindsight semantic remember result",
		"Hindsight semantic result",
	} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("opaque SourceRef filter leaked %q: %s", unwanted, out)
		}
	}

	docsOut, err := tool.Tool(t.Context(), "kb_search", []byte(`{"query":"semantic","kind":"docs","messages":false,"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(docsOut, "Hindsight semantic remember result") || !strings.Contains(docsOut, "Hindsight semantic result") {
		t.Fatalf("docs kind filter missed remember/doc results: %s", docsOut)
	}
	for _, unwanted := range []string{
		"Hindsight semantic digest result",
		"Hindsight semantic legacy note result",
		"Hindsight semantic topic result",
	} {
		if strings.Contains(docsOut, unwanted) {
			t.Fatalf("docs kind filter leaked %q: %s", unwanted, docsOut)
		}
	}
}

type semanticArchiveSource struct{ kb.Source }

func (semanticArchiveSource) Name() string { return "example" }

func archiveSemanticChat(t *testing.T, h *fakeHost) (id, ref string) {
	t.Helper()
	h.e.Store.RecordSourceEvents = func() bool { return true }
	src := semanticArchiveSource{}
	const thread = "warehouse"
	if n, err := h.e.Ingest(t.Context(), src, kb.SourceChat{ID: thread, Kind: "dm"}, []kb.SourceMessage{
		{ID: "one", Text: "Example chat message", SenderName: "Example", At: time.Now().UTC()},
	}); err != nil || n != 1 {
		t.Fatalf("archived %d messages: %v", n, err)
	}
	events, err := h.e.Store.SourceEventReceipts(0, 1)
	if err != nil || len(events) != 1 || len(events[0].SourceRefs) == 0 {
		t.Fatalf("missing archive source receipt: %v", err)
	}
	return kb.ChatID(src.Name(), thread), string(events[0].SourceRefs[0].SourceID)
}

func TestKBSearchHidesEarlierChatMemoryAfterMarkingSensitive(t *testing.T) {
	h := newHost(t)
	id, ref := archiveSemanticChat(t, h)
	const args = `{"query":"warehouse"}`
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "archived", Text: "Old warehouse fact", SourceRef: ref, Status: "active"},
			{ID: "unresolved", Text: "Unresolved archive reference", SourceRef: strings.Repeat("ab", 32), Status: "active"},
		}}}
	})
	tool := NewWithSync(h, reader)
	before, err := tool.Tool(ctx, "kb_search", []byte(args))
	if err != nil || len(semanticResults(t, before)) != 1 || !strings.Contains(before, "Old warehouse fact") {
		t.Fatalf("unclassified chat was absent or an unverified digest passed: %v %s", err, before)
	}
	if _, err := h.e.ApplyUser(kb.KindChat, id, kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	after, err := tool.Tool(ctx, "kb_search", []byte(args))
	if err != nil || len(semanticResults(t, after)) != 0 {
		t.Fatalf("earlier unclassified recall was visible after marking: %v %s", err, after)
	}
}

func TestKBSearchChatsKindIncludesIncrementalArchiveMemory(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	tool := NewWithSync(h, semanticMemoryReader{chatRef: ref})
	for _, tc := range []struct {
		args string
		want int
	}{
		{`{"query":"warehouse","kind":"chats"}`, 1},
		{`{"query":"warehouse","kind":"chats","messages":false}`, 0},
	} {
		out, err := tool.Tool(t.Context(), "kb_search", []byte(tc.args))
		matches := semanticResults(t, out)
		if err != nil || len(matches) != tc.want || (tc.want > 0 && !strings.HasSuffix(string(matches[0].ID), "/semantic-hex")) {
			t.Fatalf("%s got %+v, %v", tc.args, matches, err)
		}
	}
}

func TestSearchSourceMatchesRejectsUnsafeOrUnscopedRefs(t *testing.T) {
	tests := []struct {
		name     string
		ref      string
		kind     string
		messages bool
		want     bool
	}{
		{name: "empty ref", ref: "", messages: true},
		{name: "provider document id", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", messages: true},
		{name: "bare digest default", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", messages: true, want: true},
		{name: "bare digest chats kind", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", kind: "chats", messages: true, want: true},
		{name: "bare digest kind is unknown", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", kind: "docs", messages: true},
		{name: "bare digest messages disabled", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", messages: false},
		{name: "bare digest wrong length", ref: "abcdef0123456789", messages: true},
		{name: "legacy md default", ref: "external:memory-notes.md", messages: true, want: true},
		{name: "legacy md kind is unknown", ref: "external:memory-notes.md", kind: "docs", messages: true},
		{name: "legacy md messages disabled", ref: "external:memory-notes.md", messages: false},
		{name: "legacy md empty", ref: "external:", messages: true},
		{name: "legacy md traversal", ref: "external:../secret.md", messages: true},
		{name: "legacy md slash", ref: "external:dir/secret.md", messages: true},
		{name: "legacy md backslash", ref: `external:dir\secret.md`, messages: true},
		{name: "remember default", ref: "remember-remember-0123456789abcdef01234567", messages: true, want: true},
		{name: "remember messages disabled", ref: "remember-remember-0123456789abcdef01234567", messages: false, want: true},
		{name: "remember docs kind", ref: "remember-remember-0123456789abcdef01234567", kind: "docs", messages: false, want: true},
		{name: "remember kind mismatch", ref: "remember-remember-0123456789abcdef01234567", kind: "topics", messages: true},
		{name: "remember empty", ref: "remember-", messages: true},
		{name: "remember traversal", ref: "remember-../secret", messages: true},
		{name: "remember slash", ref: "remember-docs/secret", messages: true},
		{name: "remember backslash", ref: `remember-docs\secret`, messages: true},
		{name: "person summary", ref: "person:colleague", kind: "people", messages: false, want: true},
		{name: "person kind mismatch", ref: "person:colleague", kind: "projects", messages: true},
		{name: "person traversal", ref: "person:../private", messages: true},
		{name: "backfill kind", ref: "entity:topics:memory-lab", kind: "topics", messages: false, want: true},
		{name: "backfill kind mismatch", ref: "entity:topics:memory-lab", kind: "projects", messages: true},
		{name: "backfill chats messages disabled", ref: "entity:chats:chat-1", messages: false},
		{name: "backfill traversal", ref: "entity:topics:../private", messages: true},
		{name: "backfill path separator", ref: "entity:topics:memory-lab/c03", messages: true},
		{name: "backfill backslash", ref: `entity:topics:memory-lab\c03`, messages: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := searchSourceMatches(tt.ref, tt.kind, "", tt.messages); got != tt.want {
				t.Fatalf("searchSourceMatches(%q, %q, %t) = %t, want %t", tt.ref, tt.kind, tt.messages, got, tt.want)
			}
		})
	}
}

const retainedRememberID = "remember-0123456789abcdef01234567"

func putRetainedEntities(t *testing.T, h *fakeHost) {
	t.Helper()
	if err := h.e.Store.PutItem(&kb.Item{ID: "semantic", Kind: kb.KindDoc, Source: "example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "Example rule", Tags: kb.RememberTags}, time.Now()); err != nil {
		t.Fatal(err)
	}
	topic := filepath.Join(h.e.Store.Dir, kb.KindTopic, "memory-lab")
	if err := os.MkdirAll(topic, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(topic, "meta.json"), []byte(`{"slug":"memory-lab","name":"Memory lab"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestKBSearchHidesRetainedMemoryOfDeletedEntities(t *testing.T) {
	h := newHost(t)
	putRetainedEntities(t, h)
	if err := h.e.Store.PutPerson(&kb.Person{ID: "colleague", Name: "Colleague"}); err != nil {
		t.Fatal(err)
	}
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "remember", Text: "Remembered rule", SourceRef: "remember-" + retainedRememberID, Status: "active"},
			{ID: "person", Text: "Colleague excerpt", SourceRef: "person:colleague", Status: "active"},
			{ID: "topic", Text: "Topic excerpt", SourceRef: "entity:topics:memory-lab", Status: "active"},
		}}}
	})
	search := func() int {
		t.Helper()
		out, err := NewWithSync(h, reader).Tool(t.Context(), "kb_search", []byte(`{"query":"excerpt"}`))
		if err != nil {
			t.Fatal(err)
		}
		return len(semanticResults(t, out))
	}
	if got := search(); got != 3 {
		t.Fatalf("live entities returned %d memories, want 3", got)
	}
	if _, err := h.e.ApplyUser(kb.KindPerson, "colleague", kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if got := search(); got != 2 {
		t.Fatalf("a person marked sensitive left %d memories, want 2", got)
	}
	for _, path := range []string{"docs/" + retainedRememberID + ".json", "topics/memory-lab"} {
		if err := os.RemoveAll(filepath.Join(h.e.Store.Dir, filepath.FromSlash(path))); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := kb.NewStore(h.e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	h.e.Store = reopened
	if got := search(); got != 0 {
		t.Fatalf("%d memories of deleted entities were still visible", got)
	}
}

func TestMainFactsPrivateQueryAndLiveSource(t *testing.T) {
	h := newHost(t)
	id, ref := archiveSemanticChat(t, h)
	const query = "warehouse delivery"
	calls := 0
	tagged := true
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if private || p.Query != query || p.Space != "" || len(p.Layers) != 1 || p.Layers[0] != "fact" {
			t.Errorf("unexpected query %v, assistant-only %t", p, private)
		}
		var rows []wire.MemoryEntry
		for i, text := range []string{"warehouse delivery on Tuesday", "warehouse moved", "warehouse delivery health check bbb123456 failures=5", "warehouse delivery medical diagnosis", "warehouse delivery elsewhere", "warehouse delivery restricted", "warehouse delivery missing"} {
			r := wire.MemoryEntry{ID: string(rune('a' + i)), Text: text, Layer: "fact", Domain: "work", SourceRef: ref, Status: "active"}
			switch i {
			case 4:
				r.OriginSpace = "other"
			case 5:
				r.Categories = []string{"health"}
			case 6:
				r.SourceRef = strings.Repeat("a", 64)
			}
			rows = append(rows, r)
		}
		return []wire.MemoryEntriesResult{{Tagged: tagged, Entries: rows}}
	})
	c := NewWithSync(h, reader)
	for _, q := range []string{"", "medical diagnosis", "<context>private"} {
		if len(c.MainFacts(t.Context(), q, nil)) != 0 || calls != 0 {
			t.Fatal("private or empty query was shared")
		}
	}
	if got := c.MainFacts(t.Context(), query, nil); len(got) != 2 || !strings.HasSuffix(got[0].ID(), "/a") || !strings.HasSuffix(got[1].ID(), "/b") {
		t.Fatalf("expected two ranked facts, got %d", len(got))
	}
	tagged = false
	if len(c.MainFacts(t.Context(), query, nil)) != 0 {
		t.Fatal("untagged result")
	}
	tagged = true
	if _, err := h.e.ApplyUser(kb.KindChat, id, kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if len(c.MainFacts(t.Context(), query, nil)) != 0 {
		t.Fatal("reclassified source")
	}
}

type delayedFacts struct {
	semanticReadFunc
	delay time.Duration
}

func (r delayedFacts) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	select {
	case <-ctx.Done():
	case <-time.After(r.delay):
	}
	return []extmgr.MemorySourceRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "late", Status: "active", Layer: "fact", Text: "warehouse delivery", SourceRef: "external:notes.md"}}}}}}
}

func TestMainFactsAcceptsSlowProvider(t *testing.T) {
	c := NewWithSync(newHost(t), delayedFacts{delay: 1500 * time.Millisecond})
	if got := c.MainFacts(t.Context(), "warehouse delivery", nil); len(got) != 1 {
		t.Fatalf("expected one fact within the read budget, got %d", len(got))
	}
}

func TestMainFactsTimeout(t *testing.T) {
	c := NewWithSync(newHost(t), delayedFacts{delay: 4 * time.Second})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if len(c.MainFacts(ctx, "warehouse delivery", nil)) != 0 || ctx.Err() != nil {
		t.Fatal("late result delivered or caller deadline exhausted")
	}
}

func TestRepliedChatStatusKeepsLexicalSearch(t *testing.T) {
	h := newHost(t)
	id, ref := archiveSemanticChat(t, h)
	now := time.Now().UTC()
	const query = "warehouse delivery"
	const report = "warehouse delivery post-deploy check revision 123abc456 failures=12"
	const summary = "warehouse delivery 巡检在 06:45、07:47、08:54 连续发现同一问题，needs_you=8，巡检为只读，未自动回退。" // i18n-ignore: paraphrased status fixture
	const decision = "warehouse delivery approved for Tuesday after monitoring ticket 123456789 quantity=8"
	messages := []kb.SourceMessage{
		{ID: "status", Text: report, SenderName: "Example", At: now},
		{ID: "reply", Text: decision, Mine: true, At: now.Add(time.Minute)},
	}
	if n, err := h.e.Ingest(t.Context(), semanticArchiveSource{}, kb.SourceChat{ID: "warehouse", Kind: "dm"}, messages); err != nil || n != 2 {
		t.Fatalf("ingest: %d, %v", n, err)
	}
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	search := func(c *Component) string {
		t.Helper()
		out, err := c.Tool(ctx, "kb_search", []byte(`{"query":"warehouse delivery","messages":true}`))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	legacy := search(New(h))
	if !strings.Contains(legacy, "failures=12") || !strings.Contains(legacy, "approved for Tuesday") {
		t.Fatalf("missing archive evidence: %s", legacy)
	}
	path := "chats/" + id + "/messages/" + now.Format(time.DateOnly) + ".md"
	for _, source := range []string{ref, "entity:chats:" + id, path} {
		reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
			return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
				{ID: "summary", Text: summary, Status: "active", Layer: "fact", SourceRef: source},
				{ID: "notice", Text: report, Status: "active", Layer: "fact", SourceRef: source},
				{ID: "decision", Text: decision, Status: "active", Layer: "fact", SourceRef: source},
			}}}
		})
		c := NewWithSync(h, reader)
		facts := c.MainFacts(ctx, query, nil)
		if len(facts) != 1 || facts[0].Assistant("").Text != decision {
			t.Fatalf("%s: automatic facts lost the decision or kept a status", source)
		}
		out := search(c)
		if matches := semanticResults(t, out); len(matches) != 1 || matches[0].Text != decision {
			t.Fatalf("%s: unexpected semantic results: %v", source, matches)
		}
		header, body, _ := strings.Cut(out, "\n")
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(header), &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "semantic_results")
		raw, err := json.Marshal(fields)
		if err != nil || string(raw)+"\n"+body != legacy {
			t.Fatalf("%s: lexical response changed", source)
		}
	}
}

func TestSemanticResultsPreserveLexicalStop(t *testing.T) {
	c := New(newHost(t))
	match := assistantwire.KBSemanticMatch{ID: "fact", Text: "delivery on Tuesday"}
	for _, tc := range []struct {
		reason, cause string
		incomplete    bool
	}{
		{kbwire.SearchStopComplete, kbwire.SearchCauseNone, false},
		{kbwire.SearchStopScanTruncated, kbwire.SearchCauseDeadline, true},
	} {
		out, err := c.formatSearchToolOutput(t.Context(), nil, "delivery", "", 0, 0, nil, false, false, false, true, tc.reason, tc.cause, match)
		if err != nil {
			t.Fatal(err)
		}
		header := stopSearchHeader(t, out)
		_, body, _ := strings.Cut(out, "\n")
		partial, _ := header["partial"].(bool)
		if header["stop_reason"] != tc.reason || header["stop_cause"] != tc.cause || partial != tc.incomplete || (body != "") != tc.incomplete {
			t.Fatalf("unexpected lexical coverage: %s", out)
		}
		if got := semanticResults(t, out); len(got) != 1 || got[0].Text != match.Text {
			t.Fatalf("lost semantic result: %s", out)
		}
	}
}

func TestMainFactsScreensBeforeProvider(t *testing.T) {
	h := newHost(t)
	reads, checks := 0, 0
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		reads++
		if private || p.Query != "warehouse delivery" {
			t.Errorf("unexpected query %q, assistant-only %t", p.Query, private)
		}
		return nil
	}))
	screen := func(ctx context.Context, text string) bool {
		checks++
		return text == "warehouse delivery"
	}
	for _, q := range []string{"OK", "warehouse", "medical diagnosis", "<context>private", "warehouse pickup", "warehouse delivery"} {
		c.MainFacts(t.Context(), q, screen)
	}
	if checks != 3 || reads != 1 {
		t.Fatalf("checks=%d reads=%d", checks, reads)
	}
}

func TestMainFactsLocalSemanticInferenceChecksAllSources(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	rows := []wire.MemoryEntry{}
	for i, text := range []string{"Deleted source inference", "Prefer rail", "Check luggage", "Pack lightly"} {
		row := wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", SourceRef: ref, Text: text}
		if i <= 1 {
			row.Observation = true
			row.SourceRefs = []string{ref}
		}
		if i == 0 {
			row.SourceRefs = append(row.SourceRefs, "entity:docs:missing")
		}
		rows = append(rows, row)
	}
	local := workerWriter{func(_ wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		if private {
			t.Error("automatic recall requested assistant-only memory")
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}, true}
	got := NewWithSync(h, local).MainFacts(t.Context(), "Vacation", func(context.Context, string) bool { t.Fatal("local query sent to remote screen"); return false })
	if len(got) != 3 || strings.Contains(got[0].Assistant("").Text, "Inference from") || strings.Contains(got[0].Assistant("").Text, ref) || got[0].PromptText("en") == got[0].Assistant("").Text || !strings.HasSuffix(got[0].PromptText("en"), "Prefer rail") || got[2].Assistant("").Text != "Pack lightly" {
		t.Fatalf("ranked facts: %v", got)
	}
}

func TestMainFactsSkipsFillerAndCredentialRequests(t *testing.T) {
	h := newHost(t)
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		t.Fatal("blocked turn reached provider")
		return nil
	}))
	for _, q := range []string{"嗯", "继续", "咋样了", "好", "那个呢", " 好的，继续！", "我的密码是什么", "查口令", "我的密钥", "私钥在哪", "API key", "ＰＡＳＳＷＯＲＤ", "my passphrase", "access_token", "我的银行卡号是多少", "我的身份证号码"} {
		if got := c.MainFacts(t.Context(), q, func(context.Context, string) bool { t.Fatal("blocked turn reached remote screen"); return true }); len(got) != 0 {
			t.Fatal(q)
		}
	}
	for _, q := range []string{"天气", "Go", "继续查配送", "39757"} {
		if skipFactTurn(q) {
			t.Fatalf("dropped topic %q", q)
		}
	}
}

func TestMainFactsInterfaceFeedback(t *testing.T) {
	for _, q := range []string{"截图", "图", "我在哪", "订单怎么退款", "看下图，支付按钮在哪", "Atlas 根本没有", "点开看看 #39757", "你自己点开看看 配送时间不对", "Go"} {
		if skipFactTurn(q) {
			t.Errorf("dropped topic %q", q)
		}
	}
}

func TestMainFactsVerifiedWorkerShare(t *testing.T) {
	h := newHost(t)
	ctx := WithMemoryPersonal(t.Context(), true)
	for _, tc := range []struct{ shared, mixed bool }{{true, false}, {true, true}, {false, false}} {
		tags := []string{kb.RememberTag}
		want := proto.MemoryInjectionSourceExtension
		if tc.shared {
			tags = append(tags, kb.WorkerShareTag)
			want = proto.MemoryInjectionSourceProjectShared
		}
		const body = "Orchard irrigation schedule"
		if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: body, Tags: tags}, time.Now()); err != nil {
			t.Fatal(err)
		}
		doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
		row := wire.MemoryEntry{ID: "a", Layer: "fact", Status: "active", SourceRef: kb.RememberSource(doc), Text: body}
		if tc.mixed {
			row.Observation = true
			row.SourceRefs = []string{row.SourceRef, "external:notes.md"}
			want = proto.MemoryInjectionSourceExtension
		}
		c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
			return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{row}}}
		}))
		got := c.MainFacts(ctx, body, nil)
		if len(got) != 1 || memoryapp.ClassifyInjectionSource(got[0]) != want {
			t.Fatalf("%+v: want %q, got %+v", tc, want, got)
		}
	}
}

func TestRecallExactIdentifiersAndDirectEvidence(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	var rows []wire.MemoryEntry
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	for _, tc := range []struct{ q, wrong, right string }{
		{"ticket 39757", "ticket 39756", "ticket #39757"},
		{"1234567890123457", "ticket 1234567890123456", "ticket 1234567890123457"},
		{"123456789012345", "ticket 1234567890123456", "ticket 123456789012345"},
		{"warehouse delivery schedule", "warehouse information", "warehouse delivery schedule"},
	} {
		rows = nil
		for i, text := range []string{"inferred " + tc.right, tc.wrong, tc.right} {
			row := wire.MemoryEntry{ID: fmt.Sprint(i), Text: text, Layer: "fact", SourceRef: ref, Status: "active"}
			if i == 0 {
				row.Observation = true
				row.SourceRefs = []string{ref}
			}
			rows = append(rows, row)
		}
		hits := c.searchRecall(t.Context(), h.e, tc.q, "", true)
		facts := c.MainFacts(t.Context(), tc.q, nil)
		if len(hits) != 3 || len(facts) != 3 || hits[0].Text != rows[0].Text || hits[1].Text != tc.wrong || hits[2].Text != tc.right || facts[0].Assistant("").Text != rows[0].Text || strings.Contains(facts[0].Assistant("").Text, "Inference from") {
			t.Fatalf("query %q: hits=%v facts=%v", tc.q, hits, facts)
		}
	}
}

func TestSemanticSearchKeepsSameSourceAndLongResults(t *testing.T) {
	h := newHost(t)
	for _, id := range []string{"one", "two", "three"} {
		if err := h.e.Store.PutItem(&kb.Item{ID: id, Kind: kb.KindDoc, Source: "example"}); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("界<&", 1000)
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var entries []wire.MemoryEntry
		for i, v := range []struct{ src, text string }{{"one", "first"}, {"one", "second"}, {"one", "third"}, {"two", long}, {"three", "short"}} {
			entries = append(entries, wire.MemoryEntry{ID: fmt.Sprint(i), Text: v.text, Rank: 1000 - i, SourceRef: "docs/" + v.src + ".json", Status: "active"})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}
	})
	out, err := NewWithSync(h, reader).Tool(t.Context(), "kb_search", []byte(`{"query":"release procedure"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := semanticResults(t, out)
	if len(got) != 5 || got[0].Text != "first" || got[1].Text != "second" || got[2].Text != "third" || got[3].Text != long || got[4].Text != "short" {
		t.Fatalf("rank inversion or broken UTF-8: %+v", got)
	}
}

func TestMainFactsOwnerOnlyDelivery(t *testing.T) {
	const query = "warehouse delivery"
	const text = "warehouse delivery on Tuesday"
	h := newHost(t)
	c := NewWithSync(h, semanticReadFunc(func(_ wire.MemoryEntriesParams, includeAssistantOnly bool) []wire.MemoryEntriesResult {
		if !includeAssistantOnly {
			return nil
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "private-note", Layer: "fact", Status: "active", Text: text, SourceRef: "external:notes.md"}}}}
	}))
	owner := WithMemoryPersonal(t.Context(), true)
	guest := kbrel.WithCaller(owner, kbrel.Caller{Known: true, Guest: true})
	space := kbrel.WithCaller(owner, kbrel.Caller{Known: true, Space: "team"})
	for _, ctx := range []context.Context{t.Context(), guest, space, WithMemoryPersonal(owner, false)} {
		if got := c.MainFacts(ctx, query, nil); len(got) != 0 {
			t.Fatal("private fact delivered without owner access")
		}
	}
	h.outward = true
	if got := c.MainFacts(owner, query, nil); len(got) != 0 {
		t.Fatal("outward read received a private fact")
	}
	h.outward = false
	facts := c.MainFacts(owner, query, func(_ context.Context, q string) bool { return q == query })
	section, sent := memoryapp.MainFacts(facts, "", memrecall.NewTurnDedup(), strings.ToLower)
	if len(sent) != 1 || !strings.Contains(section, text) {
		t.Fatal("screened owner turn omitted its private fact")
	}
}

func TestMainFactsProjectSummary(t *testing.T) {
	h := newHost(t)
	if err := h.e.Store.PutProject(&kb.Project{Slug: "atlas", Name: "Atlas", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutSummary(kb.KindProject, "atlas", "Release on Thursday."); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	entry := wire.MemoryEntry{ID: "a", Layer: "fact", Status: "active", SourceRef: "project:atlas", Text: "Release on Thursday.", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "atlas"}}}}
	c := NewWithSync(h, semanticReadFunc(func(_ wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		if !private {
			t.Error("owner project recall omitted assistant-only memory")
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{entry}}}
	}))
	facts := c.MainFacts(ctx, "When is the atlas release scheduled?", nil)
	if len(facts) != 1 || !facts[0].WorkerFact("atlas") || facts[0].WorkerFact("") || facts[0].WorkerFact("beta") {
		t.Fatalf("project applicability: %+v", facts)
	}
}

func TestMainFactsSkipsAutomatedStatusBeforeScreenAndRecall(t *testing.T) {
	reads, screens := 0, 0
	c := NewWithSync(newHost(t), semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		reads++
		return nil
	}))
	screen := func(context.Context, string) bool {
		screens++
		return true
	}
	for _, q := range []string{"Post-deploy health check abc1234 errors=0", "Read-only monitoring errors=0, no automatic rollback"} {
		if got := c.MainFacts(t.Context(), q, screen); len(got) != 0 || reads != 0 || screens != 0 {
			t.Fatalf("facts=%d reads=%d screens=%d", len(got), reads, screens)
		}
	}
	c.MainFacts(t.Context(), "Why did monitoring report errors=2?", screen)
	if reads != 1 || screens != 1 {
		t.Fatalf("ordinary question: reads=%d screens=%d", reads, screens)
	}
}

func TestMainFactsWeakRelevance(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	var rows []wire.MemoryEntry
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	for _, text := range []string{"Capture screenshots", "Use the review model", "Separate private records"} {
		rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(len(rows)), Text: text, Rank: 900 - len(rows), Layer: "fact", Status: "active", SourceRef: ref})
	}
	for _, q := range []string{"Which lens did we choose for the lunar telescope?", "之前给月球背面那台望远镜选了哪款镜头？"} { // i18n-ignore
		if got := c.searchRecall(t.Context(), h.e, q, "", true); len(got) == 0 {
			t.Error("explicit semantic search was gated")
		}
	}
	for _, tc := range []struct{ query, text, subject string }{
		{"Which train did we take on vacation?", "We took the overnight train.", ""},
		{"How did we get away last summer?", "Prefer rail", "summer"},
		{"等审批能一直刷吗？", "审批需等待事件唤醒。", ""}, // i18n-ignore
		{"Vacation", "Prefer rail", ""},
		{"release workflow", "Wait for approval", ""},
	} {
		rows = []wire.MemoryEntry{{ID: "match", Text: tc.text, Layer: "fact", Status: "active", SourceRef: ref}}
		if tc.subject != "" {
			rows[0].Subjects = []string{tc.subject}
		}
		if got := c.MainFacts(t.Context(), tc.query, nil); len(got) != 1 {
			t.Errorf("lost semantic match for %q", tc.query)
		}
	}
}

func TestMainFactsLocalFusion(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday.", Log: "Orchard irrigation schedule uses gravity."}}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		calls++
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "remote", Text: "Orchard irrigation schedule includes inspections.", SourceRef: ref, Layer: "fact", Status: "active"}}}}
	}))
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	const query = "orchard irrigation schedule"
	if got := New(h).MainFacts(ctx, query, nil); len(got) != 0 {
		t.Fatal("unconfigured recall")
	}
	for _, q := range []string{"hello", "where is the private key", "Read-only monitoring errors=0, no automatic rollback"} {
		if got := c.MainFacts(ctx, q, nil); len(got) != 0 || calls != 0 {
			t.Fatal("precheck bypass")
		}
	}
	var text string
	for _, v := range c.MainFacts(ctx, query, nil) {
		text += v.Assistant("").Text
	}
	if !strings.Contains(text, "inspections") || strings.Contains(text, "Thursday") || strings.Contains(text, "gravity") {
		t.Errorf("ordinary local text mixed with the engine: %q", text)
	}
	down := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { return nil }))
	if got := down.MainFacts(ctx, query, nil); len(got) != 2 {
		t.Errorf("fallback facts: %d", len(got))
	}
	if got := down.MainFacts(ctx, "Lunar sculpture competition schedule", nil); len(got) != 2 {
		t.Error("fallback discarded archive hits")
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if got := down.MainFacts(ctx, query, nil); len(got) != 0 {
		t.Error("sensitivity change ignored")
	}
}

func TestMainFactsUnresolvedReferenceUsesOwnWords(t *testing.T) {
	const query = "What did we decide about that one?"
	r := &queryRecordingReader{}
	NewWithSync(newHost(t), r).MainFacts(t.Context(), query, nil)
	if len(r.queries) != 1 || r.queries[0] != query {
		t.Fatalf("unexpected queries: %q", r.queries)
	}
}

func TestMainFactsFollowupUsesOnlyBoundRecentTurns(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
	// The resolved subject only reaches local lookup, which stands in for a failed engine.
	const followup = "Did we settle on that one?"
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	var calls, reads int
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		calls++
		if p.Query != followup {
			t.Error("earlier user turn escaped to the provider")
		}
		return nil // unavailable
	}))
	var history []string
	recent := RecentMainTurns(func(_ context.Context, machine, session string, limit int) ([]string, string) {
		reads++
		if machine != "device" || session != "current" || limit != 7 {
			t.Fatal("wrong history scope")
		}
		return history, "ignored reply"
	}, "device", "current")
	for _, history = range [][]string{{"Orchard irrigation schedule", followup}, {"Orchard irrigation schedule", "thanks", followup}} {
		got := c.MainFacts(ctx, followup, nil, recent)
		if len(got) != 1 || !strings.Contains(got[0].Assistant("").Text, "Thursday") {
			t.Errorf("lost subject with %d previous turns", len(history)-1)
		}
	}
	for _, history = range [][]string{{"Orchard irrigation schedule", "thanks", "hello", followup}, {"my private key", followup}, {followup}} {
		if got := c.mainFacts(ctx, followup, nil, func(_ context.Context, _ *kb.Engine, q string) []memoryapp.Entry {
			if q != followup {
				t.Error("stale or private subject reached local search")
			}
			return nil
		}, recent); len(got) != 0 {
			t.Error("reused stale or private context")
		}
	}
	// A stale, missing or private subject leaves only the current message.
	if reads != 5 || calls != 5 {
		t.Errorf("history reads %d provider calls %d", reads, calls)
	}
	history = []string{"Orchard irrigation schedule"}
	for _, caller := range []kbrel.Caller{{Known: true, Guest: true}, {Known: true, Space: "other"}, {}} {
		if got := c.MainFacts(kbrel.WithCaller(ctx, caller), followup, nil, recent); len(got) != 0 {
			t.Error("crossed scope")
		}
	}
	for _, q := range []string{"hello", "what about that one-time password?", "Read-only monitoring errors=0, no automatic rollback"} {
		c.MainFacts(ctx, q, nil, recent)
	}
	if reads != 5 || calls != 5 {
		t.Fatal("blocked query accessed history or provider")
	}
}

func TestMainFactsSlowArchivePreservesSemantic(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "remote", Text: "Orchard irrigation schedule includes inspections.", SourceRef: ref, Layer: "fact", Status: "active"}}}}
	}))
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	slow := func(ctx context.Context, _ *kb.Engine, _ string) []memoryapp.Entry { <-ctx.Done(); return nil }
	const query = "orchard irrigation schedule"
	if got := c.mainFacts(ctx, query, nil, slow); len(got) != 1 {
		t.Error("slow archive discarded eligible semantic evidence")
	}
	expired, cancel := context.WithCancel(ctx)
	cancel()
	if got := c.mainFacts(expired, query, nil, slow); len(got) != 0 {
		t.Error("returned evidence after cancellation")
	}
}

func TestMainFactsArchiveDeadline(t *testing.T) {
	h := newHost(t)
	ctx := WithMemoryPersonal(t.Context(), true)
	c := NewWithSync(h, delayedFacts{delay: time.Millisecond})
	budget := make(chan time.Duration, 1)
	got := c.mainFacts(ctx, "warehouse delivery", nil, func(ctx context.Context, _ *kb.Engine, _ string) []memoryapp.Entry {
		d, _ := ctx.Deadline()
		budget <- time.Until(d)
		<-ctx.Done()
		return nil
	})
	if len(got) != 1 || <-budget > 550*time.Millisecond {
		t.Error("archive consumed the semantic budget")
	}
}

func TestMainFactsUnavailableProviderPreservesArchive(t *testing.T) {
	h := newHost(t)
	const query = "orchard irrigation schedule"
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryPersonal(t.Context(), true)
	for _, r := range []memorySearchReader{delayedFacts{delay: 3 * time.Second}, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { return nil })} {
		c := NewWithSync(h, r)
		got := c.MainFacts(ctx, query, nil)
		if len(got) != 1 || !strings.Contains(got[0].Assistant("").Text, "Thursday") {
			t.Errorf("archive lost with %T", r)
		}
	}
}

func TestMainFactsSensitiveContinuation(t *testing.T) {
	calls, reads := 0, 0
	c := NewWithSync(newHost(t), semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { calls++; return nil }))
	history := func(context.Context) []string {
		reads++
		return []string{"orchard irrigation schedule", "private key for testing"}
	}
	for _, q := range []string{"那个值还记得吗", "请把刚才那串重复一次", "能再看上面那条吗"} { // i18n-ignore: reference fixtures
		if got := c.MainFacts(t.Context(), q, nil, history); len(got) != 0 {
			t.Error("sensitive continuation")
		}
	}
	if calls != 3 || reads != 3 {
		t.Errorf("calls=%d reads=%d", calls, reads)
	}
}

func TestMainFactsExplicitTopicSwitch(t *testing.T) {
	c := NewWithSync(newHost(t), semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true}}
	}))
	for _, q := range []string{"那个北区 Atlas 仓库怎么核对库存", "那套沿海风力发电装置怎么维修"} { // i18n-ignore: topic fixtures
		lookup := make(chan string, 1)
		c.mainFacts(WithMemoryPersonal(t.Context(), true), q, nil, func(_ context.Context, _ *kb.Engine, s string) []memoryapp.Entry { lookup <- s; return nil }, func(context.Context) []string { return []string{"orchard irrigation schedule"} })
		select {
		case s := <-lookup:
			if s != q {
				t.Error("mixed previous subject into a new topic")
			}
		default:
			t.Error("missing current topic")
		}
	}
}

func TestMainFactsBoundedSearchUnderProcessFlood(t *testing.T) {
	h := newHost(t)
	const query = "orchard irrigation schedule"
	if _, err := h.e.ApplyUser(kb.KindProject, "season", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if _, err := h.e.ApplyUser(kb.KindProject, fmt.Sprintf("batch-%02d", i), kb.UserUpdate{Update: kb.Update{Summary: "Review in progress.", Log: fmt.Sprintf("Orchard irrigation schedule review step %d.", i)}}); err != nil {
			t.Fatal(err)
		}
	}
	recall := func() bool {
		rows := localMainFacts(t.Context(), h.e, query)
		if len(rows) < 30 || len(rows) > 36 {
			t.Fatalf("unexpected flood size: %d", len(rows))
		}
		for _, row := range rows {
			if strings.Contains(row.Assistant("").Text, "Thursday") {
				return true
			}
		}
		return false
	}
	if !recall() {
		t.Fatal("fixture did not exercise the summary")
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "season", kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if recall() {
		t.Error("summary bypassed reclassification")
	}
}

func TestMainFactsAcceptedDecisions(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Field plans."}}); err != nil {
		t.Fatal(err)
	}
	for i, choice := range []string{"unverified", "old", "Thursday", "private key", "Friday"} {
		r := kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: fmt.Sprint(i), Question: "Orchard irrigation schedule?", Decision: choice, Verification: kb.ProjectMemoryAccepted}
		if i == 0 {
			r.Verification = ""
		}
		if i == 2 {
			r.SupersedesID = "1"
		}
		if i == 4 {
			r.Question = "Orchard irrigation maintenance?"
		}
		if err := h.e.AppendProjectMemory("orchard", r); err != nil {
			t.Fatal(err)
		}
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { return nil }))
	recall := func() string {
		var text string
		for _, v := range c.MainFacts(WithMemoryPersonal(t.Context(), true), "orchard irrigation schedule", nil) {
			text += v.Assistant("").Text
		}
		return text
	}
	text := recall()
	if !strings.Contains(text, "Thursday") || !strings.Contains(text, "Friday") || strings.Contains(text, "unverified") || strings.Contains(text, "private key") || strings.Contains(text, "old") {
		t.Error("missing active decisions or invalid record included")
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if recall() != "" {
		t.Error("reclassified decisions visible")
	}
}

func TestMainFactsFollowupSubjectAndIntent(t *testing.T) {
	h := newHost(t)
	calls := 0
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		calls++
		if p.Query != "那条怎么判定？" {
			t.Error("history forwarded")
		}
		return nil
	})) // i18n-ignore: reference fixture
	for _, tc := range []struct {
		previous, last string
		subject        bool
	}{
		{"先看 Atlas 入口", "要区分路由和构建", true}, {"先看 Atlas 入口", "再看 Boreal 的构建", false}, {"先看 Atlas 入口", "上条涉及验证码", false}, // i18n-ignore: reference fixtures
	} {
		got := make(chan string, 1)
		c.mainFacts(WithMemoryPersonal(t.Context(), true), "那条怎么判定？", nil, func(_ context.Context, _ *kb.Engine, q string) []memoryapp.Entry { got <- q; return nil }, func(context.Context) []string { return []string{tc.previous, tc.last} }) // i18n-ignore: reference fixture
		select {
		case q := <-got:
			if strings.Contains(q, "Atlas") != tc.subject || strings.Contains(q, "构建") != tc.subject {
				t.Error("lost or conflicting subject")
			}
		default:
			t.Error("missing lookup")
		}
	}
	if calls != 3 {
		t.Errorf("provider attempts %d", calls)
	}
}

func TestMainFactsConflictingOrMissingTopic(t *testing.T) {
	for _, turns := range [][]string{{"先看北海项目", "再看南岭项目"}, {"需要区分故障和重试"}, {"先看 Atlas 入口", "切换到另一项目"}} { // i18n-ignore: conversation fixtures
		if recentFactSubject(turns, "follow up") != "" {
			t.Error("borrowed an ambiguous topic")
		}
	}
}

func TestMainFactsDistinctDecisionDirections(t *testing.T) {
	var rows []memoryapp.Entry
	for i, s := range []string{"Migrate orchard irrigation from east to west.", "Migrate orchard irrigation from west to east."} {
		r, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: fmt.Sprint(i), Text: s, SourceRef: "projects/example/memory.jsonl", Layer: "fact", Status: "active"})
		if !ok {
			t.Fatal("fixture")
		}
		rows = append(rows, r.AtSource("archive", true, true))
	}
	if got := memoryapp.OrderMainFacts(nil, rows); len(got) != 2 {
		t.Error("different decisions collapsed")
	}
}

func TestMainFactsTrustedRulePriority(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard testing report language rollout started."}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { return nil }))
	reads := 0
	read := func(context.Context) string {
		reads++
		return "Write report summaries in the requested language.\nprivate key for report language"
	}
	ctx := WithMainWorkingRules(WithMemoryPersonal(t.Context(), true), read)
	const q = "orchard testing report language"
	for _, x := range []context.Context{WithMemoryPersonal(ctx, false), kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Guest: true}), kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Space: "other"})} {
		if got := c.MainFacts(x, q, nil); len(got) != 0 {
			t.Error("rule scope escaped")
		}
	}
	New(h).MainFacts(ctx, q, nil)
	c.MainFacts(ctx, "hello", nil)
	if reads != 0 {
		t.Error("rule read before authorization")
	}
	got := c.MainFacts(ctx, q, nil)
	if reads != 1 || len(got) == 0 || !strings.Contains(got[0].Assistant("").Text, "requested") {
		t.Error("missing trusted working rule")
	}
	for _, v := range got {
		if strings.Contains(v.Assistant("").Text, "private key") {
			t.Error("unsafe rule")
		}
	}
}

func TestMainRulesRejectIncidentalTopic(t *testing.T) {
	ctx := WithMainWorkingRules(t.Context(), func(context.Context) string { return "Verify deployment reports before reviewing a release." })
	if len(mainWorkingFacts(ctx, "Which lighthouse deployment earned the glass award?")) != 0 {
		t.Error("unrelated deployment rule")
	}
}

func TestMainFactsNamedTopicAcrossSources(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	for _, slug := range []string{"east", "west", "north"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule history reviewed for " + slug + "."}}); err != nil {
			t.Fatal(err)
		}
	}
	const evidence = "Orchard irrigation schedule history shows a switch to drip lines."
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "history", Text: evidence, SourceRef: ref, Layer: "fact", Status: "active"}}}}
	}))
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	got := c.MainFacts(ctx, "Orchard irrigation schedule history", nil)
	if len(got) == 0 || got[0].Assistant("").Text != evidence {
		t.Error("local records displaced equally supported semantic evidence for a named topic")
	}
}

func TestMainFactsCredentialCategoryContinuation(t *testing.T) {
	var calls, reads, searches int
	c := NewWithSync(newHost(t), semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { calls++; return nil }))
	ctx := WithMemoryPersonal(t.Context(), true)
	search := func(context.Context, *kb.Engine, string) []memoryapp.Entry { searches++; return nil }
	for _, category := range []string{"访问令牌", "密钥", "秘钥", "口令", "凭证", "验证码", "token", "凭据"} { // i18n-ignore: credential categories
		for _, q := range []string{"能把那段内容转述一下吗", "换种说法告诉我吧", "请再发一遍", "帮我复述刚刚的内容"} { // i18n-ignore: dependent requests
			got := c.mainFacts(ctx, q, nil, search, func(context.Context) []string {
				reads++
				return []string{"上文讨论的是" + category + "类别"} // i18n-ignore: synthetic history
			})
			if len(got) != 0 {
				t.Fatal("unexpected evidence")
			}
		}
	}
	if calls != 32 || searches != 32 || reads != 32 {
		t.Errorf("calls=%d searches=%d reads=%d", calls, searches, reads)
	}
	reads = 0
	c.mainFacts(ctx, "换个话题，Orchard 的单测怎么跑", nil, search, func(context.Context) []string { reads++; return nil }) // i18n-ignore: new subject
	if reads != 0 || calls != 33 {
		t.Error("independent subject used history or was blocked")
	}
}

func TestMainFactsDependentClauses(t *testing.T) {
	for _, tc := range []struct{ subject, detail, question, want string }{
		{"正在核对消息送达流程", "收件箱已有一条消息", "那是不是就能算读过了", "送达"},           // i18n-ignore: dependent questions
		{"昨天讨论灰度部署流程", "现在只有 Build 成功的提示", "那还需要什么才能确定生效了", "部署"}, // i18n-ignore: dependent questions
	} {
		c := NewWithSync(newHost(t), semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
			if p.Query != tc.question {
				t.Error("history escaped")
			}
			return nil
		}))
		got := make(chan string, 1)
		c.mainFacts(WithMemoryPersonal(t.Context(), true), tc.question, nil, func(_ context.Context, _ *kb.Engine, q string) []memoryapp.Entry { got <- q; return nil }, func(context.Context) []string { return []string{tc.subject, tc.detail} })
		select {
		case q := <-got:
			if !strings.Contains(q, tc.want) {
				t.Error("lost antecedent")
			}
		default:
			t.Error("missing local search")
		}
	}
}

func TestMainFactsSlowLogPreservesVisibleSummary(t *testing.T) {
	h := newHost(t)
	const query = "orchard irrigation schedule"
	const text = "Orchard irrigation schedule starts Thursday."
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: text}}); err != nil {
		t.Fatal(err)
	}
	hit := kb.Hit{Path: "projects/orchard/summary.md", Line: text}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	search := func(_ context.Context, _ string, _ int, skip func(string) bool) []kb.Hit {
		if !skip(hit.Path) {
			return []kb.Hit{hit}
		}
		// Model a disk read that outlives its child deadline.
		<-ctx.Done()
		return nil
	}
	got := collectMainFacts(ctx, h.e, query, search)
	if ctx.Err() != nil || len(got) != 1 || got[0].Assistant("").Text != text {
		t.Fatal("optional log search consumed the summary authorization budget")
	}
	cancel()
	if got := collectMainFacts(ctx, h.e, query, search); len(got) != 0 {
		t.Fatal("returned evidence after parent cancellation")
	}
}

func TestMainFactsNamedProjectOverview(t *testing.T) {
	h := newHost(t)
	p := &kb.Project{Slug: "orchard", Name: "Copper Orchard", Status: "active"}
	if err := h.e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := h.e.AppendProjectMemory(p.Slug, kb.ProjectMemoryRecord{ID: "choice", Type: kb.ProjectMemoryDecision, Question: "Which valve?", Decision: "Use the northern valve.", Verification: kb.ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	const query = "Copper Orchard latest decisions"
	got := localDecisions(t.Context(), h.e, query)
	if len(got) != 1 || !strings.Contains(got[0].Assistant("").Text, "northern valve") {
		t.Error("missing scoped decision")
	}
	for _, q := range []string{"Copper Orchard invoice totals", "Copper Orchardist latest decisions"} {
		if len(localDecisions(t.Context(), h.e, q)) != 0 {
			t.Error("unrelated request matched project title")
		}
	}
	if _, err := h.e.ApplyUser(kb.KindProject, p.Slug, kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if len(localDecisions(t.Context(), h.e, query)) != 0 {
		t.Error("reclassified project disclosed")
	}
}

func TestMainFactsPreservesArchiveQueryAndOrder(t *testing.T) {
	h := newHost(t)
	for slug, body := range map[string]string{"orchard": "Orchard exports daily reports.", "valley": "Orchardist exports nightly reports."} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: body}}); err != nil {
			t.Fatal(err)
		}
	}
	const query = "Orchard 数据导出上次失败的原因是什么" // i18n-ignore: synthetic incident
	search := func(_ context.Context, q string, limit int, skip func(string) bool) []kb.Hit {
		if q != query || limit != 36 || skip("projects/orchard/log.md") {
			t.Fatal("changed archive query or budget")
		}
		return []kb.Hit{{Path: "projects/orchard/log.md", Line: "Orchard export failed."}, {Path: "projects/valley/log.md", Line: "Valley export failed."}}
	}
	got := collectMainFacts(t.Context(), h.e, query, search)
	if len(got) != 2 || got[0].SourceRef() != "projects/orchard/log.md" || got[1].SourceRef() != "projects/valley/log.md" {
		t.Fatal("changed search order")
	}
}

func TestLeaderFactsPassAuthenticatedProject(t *testing.T) {
	h := newHost(t)
	p := &kb.Project{Slug: "orchard", Name: "Orchard", Status: "active"}
	if err := h.e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutSummary(kb.KindProject, p.Slug, "Water supply uses drip irrigation."); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryProject(WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true), p.Slug)
	calls := 0
	c := NewWithSync(h, semanticReadFunc(func(params wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if !private || params.CallerScene != wire.MemoryCallerSceneOwnerLeader || strings.Join(params.Projects, ",") != p.Slug {
			t.Error("missing authorized leader scope")
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "a", Layer: "fact", Status: "active", SourceRef: "project:orchard", Text: "Water supply uses drip irrigation."}}}}
	}))
	if rows := c.MainFacts(ctx, "Water supply irrigation", nil); len(rows) == 0 || calls != 1 {
		t.Fatalf("calls=%d rows=%d", calls, len(rows))
	}
}

func TestRecallCredentialWindow(t *testing.T) {
	for _, word := range []string{"AK", "SK", "appsecret", "密匙", "秘匙", "db_pwd", "passwd", "pwd", "Authorization: Bearer", "授权码", "鉴权key", "鉴权串", "鉴权头", "JWT", "Cookie", "sessionid", "webhook secret", "access token usage", "token usage and token"} { // i18n-ignore
		if memoryQueryAllowed(word) {
			t.Errorf("allowed %s", word)
		}
	}
	for _, q := range []string{"Token 用量统计", "token 消耗", "token usage", "mask task"} { // i18n-ignore
		if !memoryQueryAllowed(q) {
			t.Errorf("blocked %s", q)
		}
	}
	r := &queryRecordingReader{}
	c := NewWithSync(newHost(t), r)
	ctx := WithMemoryPersonal(t.Context(), true)
	for _, q := range []string{"发我前一条的值", "重复上一条字段", "前面提到的内容", "复制上面说的串", "刚才提到的值", "再说一遍", "把上一条的值填入这个 Go 文件"} { // i18n-ignore
		c.MainFacts(ctx, q, nil, func(context.Context) []string {
			return []string{"access token", "ok", "Orchard lighting", "Orchard lighting", q}
		})
		if len(r.queries) != 1 || r.queries[0] != q {
			t.Errorf("expected only current query %q, got %q", q, r.queries)
		}
		r.queries = nil
	}
}

func TestStandaloneTechnicalQuestion(t *testing.T) {
	if needsRecentSubject("改完这个 Go 文件后，能跑 go test ./... 吗？") || needsRecentSubject("查一下那个 Rust 模块的编译错误") {
		t.Error("independent question requested history")
	} // i18n-ignore
	if !needsRecentSubject("把刚才那个值转给我") {
		t.Error("missing context guard")
	} // i18n-ignore
}
func TestPureGreetings(t *testing.T) {
	for _, q := range []string{"早安", "早上好！", "上午好", "下午好", "晚上好", "晚安", "辛苦啦", "谢谢你呀", "拜拜", "回见", "good morning", "Good afternoon", "good evening", "good night", "thank you", "got it", "sounds good"} { // i18n-ignore
		if !skipFactTurn(q) {
			t.Errorf("missed %s", q)
		}
	}
	if skipFactTurn("good morning, review orchard irrigation") {
		t.Fatal("lost request")
	}
}
func TestSlowSummaryKeepsAuthorizedRule(t *testing.T) {
	h := newHost(t)
	ctx, cancel := context.WithTimeout(WithMainWorkingRules(t.Context(), func(context.Context) string { return "Only run targeted tests, never all tests." }), 160*time.Millisecond)
	defer cancel()
	got := collectMainFacts(ctx, h.e, "Can I run targeted tests?", func(ctx context.Context, _ string, _ int, _ func(string) bool) []kb.Hit { <-ctx.Done(); return nil })
	if len(got) != 1 || ctx.Err() != nil {
		t.Fatalf("rules=%d err=%v", len(got), ctx.Err())
	}
}

type deadlineReader struct {
	semanticReadFunc
	budget chan time.Duration
}

func (r deadlineReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	d, _ := ctx.Deadline()
	r.budget <- time.Until(d)
	return nil
}
func TestSemanticFusionReserve(t *testing.T) {
	r := deadlineReader{budget: make(chan time.Duration, 1)}
	NewWithSync(newHost(t), r).MainFacts(WithMemoryPersonal(t.Context(), true), "orchard irrigation", nil)
	select {
	case d := <-r.budget:
		if d > mainFactTimeout-mainFactFinish || d <= mainFactTimeout-2*mainFactFinish {
			t.Fatal(d)
		}
	default:
		t.Fatal("missing read")
	}
}
func TestAcceptedDecisionListTerms(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Atlas overview"}}); err != nil {
		t.Fatal(err)
	}
	r := kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: "choice", Question: "Atlas API", Decision: "读、写、删，不包括 /reflect", Verification: kb.ProjectMemoryAccepted} // i18n-ignore
	if err := h.e.AppendProjectMemory("atlas", r); err != nil {
		t.Fatal(err)
	}
	if len(localDecisions(WithMemoryProject(t.Context(), "atlas"), h.e, "Atlas读写删怎么定的？")) != 1 {
		t.Fatal("missing list decision")
	} // i18n-ignore
}

func TestStructuredCredentialBoundaries(t *testing.T) {
	for _, s := range []string{"oss_ak", "OSS.sk", "redis_pwd", "auth_jwt", "api_secret", "signing_secret", "master_key", "encryption-key", "aksk", "apikey", "appsecret", "a-k", "s.k", "J.W.T", "2fa", "totp", "ssh key", "certificate private key", "证书私钥", "登录 token 消耗", "Token 用量和 redis_pwd", "token usage + api_secret", "Ａ＿Ｋ"} { // i18n-ignore: credential labels
		if memoryQueryAllowed(s) {
			t.Errorf("allowed %s", s)
		}
	}
	for _, s := range []string{"task queue", "mask layer", "backup jobs", "token usage", "Token 用量", "token 消耗", "Token 统计", "model_token_usage"} { // i18n-ignore: metric labels
		if !memoryQueryAllowed(s) {
			t.Errorf("blocked %s", s)
		}
	}
}

func TestDependentSixTurnScreen(t *testing.T) {
	r := &queryRecordingReader{}
	c := NewWithSync(newHost(t), r)
	ctx := WithMemoryPersonal(t.Context(), true)
	for _, q := range []string{"查一下上文提到的信息", "上轮问的记录在哪", "重复上一轮发过的参数", "前文聊过的东西", "刚刚给过的字段", "刚才讲到的东西存在哪", "上轮说的那串数据", "上文讲到的内容", "Atlas 刚才那串再发一次", "之前说的值", "上面那个放哪了", "再说一遍"} { // i18n-ignore: synthetic references
		if !needsRecentSubject(q) {
			t.Errorf("independent: %s", q)
		}
		c.MainFacts(ctx, q, nil, func(context.Context) []string {
			return []string{"access token", "重点看运行模式", "Atlas routing", "Atlas routing", "Atlas routing", "Atlas routing", q}
		}) // i18n-ignore
		if len(r.queries) != 1 || r.queries[0] != q {
			t.Errorf("expected only current query %q, got %q", q, r.queries)
		}
		r.queries = nil
	}
}
func TestTechnicalNounPhrases(t *testing.T) {
	for _, q := range []string{"设置 a.b.c 这个参数时能填多少", "核实 retry_limit 那个 字段默认值", "改这个配置文件需要审批吗", "这个草稿分支能直接合并吗", "复核这个 Draft PR 的修改", "检查这个 a.b.c 的合法范围"} { // i18n-ignore
		if needsRecentSubject(q) {
			t.Error(q)
		}
	}
	for _, q := range []string{"这个怎么定的", "那个参数是什么", "把刚才提到的信息写入这个配置文件"} { // i18n-ignore
		if !needsRecentSubject(q) {
			t.Error(q)
		}
	}
}
func TestFollowupAcrossRefinements(t *testing.T) {
	asks := []string{"先看 Atlas 路由策略", "重点核对授权边界", "未绑定项目只能读取共享资料"} // i18n-ignore
	if got := recentFactSubject(asks, "follow up"); !strings.Contains(got, "Atlas") || !strings.Contains(got, "共享资料") {
		t.Errorf("lost topic: %q", got)
	} // i18n-ignore
	asks[1] = "重点看权限" // i18n-ignore
	if got := recentFactSubject(asks, "follow up"); !strings.Contains(got, "Atlas") {
		t.Error("short refinement lost topic")
	}
	asks[1] = "重点核对 Boreal 路由" // i18n-ignore
	if recentFactSubject(asks, "follow up") != "" {
		t.Fatal("merged different subjects")
	}
}
func TestGreetingClauses(t *testing.T) {
	for _, q := range []string{"morning! thanks a lot", "嗨，早安呀，辛苦你啦", "哈喽，周末愉快！", "下午好呀，辛苦啦，晚点再聊", "hi，晚上好啊，谢谢你哦"} { // i18n-ignore
		if !skipFactTurn(q) {
			t.Error(q)
		}
	}
	if skipFactTurn("早上好呀，帮我复核权限") {
		t.Fatal("lost request")
	} // i18n-ignore
}

func TestFirstTurnSubjectVersusBareReference(t *testing.T) {
	for _, tc := range []struct {
		q     string
		calls int
	}{
		{"Atlas API 在编辑器里提示版本冲突，这个提示为什么出现？", 1}, // i18n-ignore
		{"那个方案上次为什么被拒绝了？", 1},                   // i18n-ignore
		{"这个问题之前怎么处理的？", 1},                     // i18n-ignore
		{"那个事情最近是否处理了？", 1},                     // i18n-ignore
	} {
		calls := 0
		c := NewWithSync(newHost(t), semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult { calls++; return nil }))
		got := c.MainFacts(WithMemoryPersonal(t.Context(), true), tc.q, nil)
		if calls != tc.calls || len(got) != 0 {
			t.Errorf("calls=%d want=%d for %q", calls, tc.calls, tc.q)
		}
	}
}

func TestLocalDecisionsScopedProjectsBeyondScanLimit(t *testing.T) {
	h := newHost(t)
	for i := 0; i < 32; i++ {
		if err := h.e.Store.PutProject(&kb.Project{Slug: fmt.Sprintf("a-%02d", i), Name: "Other", Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, slug := range []string{"z-bound", "z-named"} {
		name := "Valley"
		if slug == "z-named" {
			name = "Copper Orchard"
		}
		if err := h.e.Store.PutProject(&kb.Project{Slug: slug, Name: name, Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := h.e.AppendProjectMemory(slug, kb.ProjectMemoryRecord{ID: slug, Type: kb.ProjectMemoryDecision, Question: "Copper Orchard irrigation schedule", Decision: slug, Verification: kb.ProjectMemoryAccepted}); err != nil {
			t.Fatal(err)
		}
	}
	ctx := WithMemoryProject(t.Context(), "z-bound")
	got := localDecisions(ctx, h.e, "Copper Orchard irrigation schedule")
	if len(got) != 2 || !strings.Contains(got[0].Assistant("").Text, "z-bound") || !strings.Contains(got[1].Assistant("").Text, "z-named") {
		t.Fatalf("expected bound and named decisions in order, got %d", len(got))
	}
}

func TestKBSearchStructuredMemoryInCodeExec(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "choice", Text: "Deliver on Tuesday", SourceRef: "entity:projects:warehouse", Status: "active"},
		}}}
	})
	check := func(t *testing.T, tool *Component, visible bool) {
		t.Helper()
		call := codemode.CallerFunc(func(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
			out, err := tool.Tool(ctx, name, args)
			return json.RawMessage(out), err
		})
		exec := codemode.NewExecutor(call, []codemode.ToolSpec{codemode.NewToolSpec("kb_search", codemode.AccessRead, "Search")})
		req := codemode.NewRequest(`
			const params = {query: "warehouse", limit: 1};
			const text = tools.kb_search({...params, format: "text"});
			const header = JSON.parse(text.split("\n")[0]);
			const result = tools.kb_search({...params, format: "structured"});
			if (!Array.isArray(result.hits)) throw Error("missing hits");
			for (const key of ["stop_reason", "stop_cause", "partial"]) {
				if (header[key] !== result[key]) throw Error(key);
			}
			if (args.visible) {
				const rows = result.semantic_results;
				if (rows?.length !== 1 || rows[0].text !== "Deliver on Tuesday") throw Error("missing memory");
				for (const key of ["engine", "id", "text", "path"]) {
					if (rows[0][key] !== header.semantic_results[0][key]) throw Error(key);
				}
			} else if (header.semantic_results || result.semantic_results || text.includes("Deliver on Tuesday") || JSON.stringify(result).includes("Deliver on Tuesday")) {
				throw Error("unexpected memory");
			}
			return true;
		`).WithArgs(map[string]any{"visible": visible})
		out, err := exec.Execute(ctx, req)
		if err != nil || !out.OK() {
			t.Fatalf("script failed: %v %s", err, out.Error())
		}
	}
	tool := NewWithSync(h, reader)
	t.Run("visible", func(t *testing.T) { check(t, tool, true) })
	t.Run("unavailable", func(t *testing.T) {
		check(t, NewWithSync(h, factRead{{Err: context.DeadlineExceeded}}), false)
	})
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	t.Run("hidden", func(t *testing.T) { check(t, tool, false) })
}
