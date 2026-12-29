package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/kbtools/kbtoolstest"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

func qaMemoryPage(entries ...wire.MemoryEntry) []wire.MemoryEntriesResult {
	return []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}
}

// memoryExtensionTestBatch maps one source's pages through the domain parser directly, with the same
// entry, tag, ordering and budget result the production merge uses. Tests about multiple sources,
// duplicates across sources or failed sources call memoryExtensionMerge.
func memoryExtensionTestBatch(pages []wire.MemoryEntriesResult) memoryExtensionBatch {
	entries, tagged, standingBytes, _ := memoryapp.BatchOf(pages)
	return memoryExtensionBatch{Entries: entries, Tagged: tagged, StandingBytes: standingBytes}
}

// assistantEntries converts parsed entries as the assembler's source boundary does.
func (b memoryExtensionBatch) assistantEntries() []proto.AssistantEntry {
	return (memoryapp.Scene{}).WithCallerScene(wire.MemoryCallerSceneOwnerMain).Entries(b.Entries, "")
}

// Merge rules: failed source contributes nothing, untagged entries are unknown, duplicate ids keep the first.
func TestMemoryExtensionMerge(t *testing.T) {
	b, failed := memoryExtensionMerge([]extmgr.MemorySourceRead{
		{Extension: "qa-memory", Name: "QA Memory", Pages: qaMemoryPage(wire.MemoryEntry{ID: "qa-a", Text: "qa: a", Status: "active", OriginSpace: "qa-plain"})},
		{Extension: "qa-old", Name: "QA Old", Pages: []wire.MemoryEntriesResult{{Entries: []wire.MemoryEntry{
			{ID: "qa-a", Text: "qa: again", Status: "active"}, {ID: "qa-b", Text: "qa: b", Status: "active"}}}}},
		{Extension: "qa-broken", Name: "QA Broken", Err: errors.New("no answer in 5s")},
	})
	if !failed || !b.Tagged || len(b.Entries) != 2 || strings.Join(b.Names, ",") != "QA Memory,QA Old" {
		t.Fatalf("%+v failed %v", b, failed)
	}
	if got := b.assistantEntries(); got[0].ID != memoryExtensionIDPrefix+"qa-a" || got[0].OriginSpace != "qa-plain" || got[1].ID != memoryExtensionIDPrefix+"qa-b" || got[1].OriginSpace != entryTrackUnknown {
		t.Fatalf("%+v", b.Entries)
	}
	s, _ := memoryExtensionService(t, true)
	if u := s.memoryExtensionUses(context.Background(), true)(memoryExtensionBatch{Entries: b.Entries[1:]}.assistantEntries()[0]); u.Known || !u.Sensitive() {
		t.Errorf("an untagged source's entry = %+v, want not known", u)
	}
	if b, failed := memoryExtensionMerge(nil); failed || len(b.Entries) != 0 {
		t.Errorf("no sources: %+v %v", b, failed)
	}
}

// The cache reads each generation, and again sooner after a failed read.
func TestMemoryExtensionCache(t *testing.T) {
	if got := extmgr.DefaultMemoryReadBounds().CallTimeout; got != 10*time.Second {
		t.Fatalf("extension call timeout = %s, want 10s", got)
	}
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	r := &kbtoolstest.PoolReader{Out: []extmgr.MemorySourceRead{{Extension: "qa-memory", Name: "QA Memory",
		Pages: qaMemoryPage(wire.MemoryEntry{ID: "qa-a", Text: "qa: a", Status: "active", Standing: true})}}}
	advance := func(d time.Duration) { r.Mu.Lock(); now = now.Add(d); r.Mu.Unlock() }
	c := &memoryExtensionCache{r: r, now: func() time.Time { r.Mu.Lock(); defer r.Mu.Unlock(); return now }}
	for range 3 {
		if b, err := c.MemoryExtensionEntries(ctx, true); err != nil || len(b.Entries) != 1 || !b.Entries[0].IsStanding() {
			t.Fatalf("%+v %v", b, err)
		}
	}
	if n := r.ReadsNow(t, c.cache()); n != 1 {
		t.Fatalf("read %d times within a minute, want 1", n)
	}
	r.Mu.Lock()
	r.Gen++
	r.Mu.Unlock()
	_, _ = c.MemoryExtensionEntries(ctx, true)
	if n := r.ReadsNow(t, c.cache()); n != 2 {
		t.Fatalf("an extension changed: read %d times, want 2", n)
	}
	// A minute later the kept batch is used at once and read again in the background.
	advance(memrecall.CacheFresh + time.Second)
	if b, err := c.MemoryExtensionEntries(ctx, true); err != nil || len(b.Entries) != 1 {
		t.Fatalf("a stale batch is used while read again: %+v %v", b, err)
	}
	if n := r.ReadsNow(t, c.cache()); n != 3 {
		t.Fatalf("a minute later: read %d times, want 3", n)
	}
	r.Mu.Lock()
	r.Out = []extmgr.MemorySourceRead{{Extension: "qa-memory", Err: errors.New("not_ready: loading")}}
	r.Gen++
	r.Mu.Unlock()
	if b, _ := c.MemoryExtensionEntries(ctx, true); len(b.Entries) != 1 {
		t.Fatalf("a failed source after generation change keeps last good batch: %+v", b)
	}
	if n := r.ReadsNow(t, c.cache()); n != 4 {
		t.Fatalf("a failed read: read %d times, want 4", n)
	}
	advance(memrecall.CacheRetryBase + time.Second)
	_, _ = c.MemoryExtensionEntries(ctx, true)
	if n := r.ReadsNow(t, c.cache()); n != 5 {
		t.Fatalf("after a failure: read %d times, want 5", n)
	}
	// The extensions' manager is a source as soon as the service is given it; a fake that reads none is not.
	s := newTestService(t, newFakeHub())
	s.setMemorySources(struct{}{})
	if s.memoryExtension != nil {
		t.Fatal("a manager without memory sources became one")
	}
	s.setMemorySources(r)
	if _, ok := s.memoryExtension.(*memoryExtensionCache); !ok {
		t.Fatalf("source %T", s.memoryExtension)
	}
}

// Standing never waits for a cold generation; a read ending on an older generation is followed within the same wait.
func TestMemoryExtensionCacheNoWaitAndGeneration(t *testing.T) {
	ctx := context.Background()
	r := &kbtoolstest.PoolReader{Out: []extmgr.MemorySourceRead{{Extension: "qa-memory", Name: "QA Memory",
		Pages: qaMemoryPage(wire.MemoryEntry{ID: "qa-a", Text: "qa: a", Status: "active", Standing: true})}}}
	c := &memoryExtensionCache{r: r}
	if b := c.CachedMemoryExtensionEntries(ctx); len(b.Entries) != 0 {
		t.Fatalf("no batch yet: %+v", b)
	}
	if n := r.ReadsNow(t, c.cache()); n != 1 {
		t.Fatalf("the standing context started %d reads, want 1", n)
	}
	if b := c.CachedMemoryExtensionEntries(ctx); len(b.Entries) != 1 {
		t.Fatalf("the next message: %+v", b)
	}
	// An extension changes while the next read runs: that read is of the older generation, so a second is made.
	r.Mu.Lock()
	r.Gen++
	r.OnRead = func(n int) {
		if n == 2 {
			r.Mu.Lock()
			r.Gen++
			r.Mu.Unlock()
		}
	}
	r.Mu.Unlock()
	if b, err := c.MemoryExtensionEntries(ctx, true); err != nil || len(b.Entries) != 1 {
		t.Fatalf("after a change during the read: %+v %v", b, err)
	}
	if n := r.ReadsNow(t, c.cache()); n != 3 {
		t.Fatalf("read %d times, want 3 (the one of the older generation, then the current)", n)
	}
}

func TestDecisionsQueryMemoryTags(t *testing.T) {
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-workflow", Text: "qa: release checks include a rollback rehearsal", Facet: "workflow", Subjects: []string{"project-alpha"}, Status: "active"},
		{ID: "qa-unrelated", Text: "qa: prepare a weekly note", Facet: "judgement", Status: "active"},
		{ID: "qa-finance", Text: "qa: private budget", Facet: "workflow", Categories: []string{categoryFinance}, OriginSpace: "qa-finance", Status: "active"},
	}}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionTestBatch([]wire.MemoryEntriesResult{page})}
	for _, tc := range []struct{ tag, want string }{
		{"workflow", "qa-workflow"}, {"WORKFLOW", "qa-workflow"}, {"judgement", "qa-unrelated"},
		{"release rollback", "qa-workflow"}, {"  ROLLBACK \t RELEASE  ", "qa-workflow"},
		{"project-al", "qa-workflow"}, {"project-al workflow rollback", "qa-workflow"},
		{"release absent", "qa-workflow"}, {"nonexistent", ""}, {"finance", ""},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			args, _ := json.Marshal(map[string]string{"tag": tc.tag})
			raw, err := s.toolEntries(t.Context(), "qa-machine", "qa-main", "decisions_query", args)
			if err != nil {
				t.Fatal(err)
			}
			mem, _ := parseRecalledMemory(t, raw)
			if tc.want == "" {
				if len(mem) != 0 {
					t.Fatalf("unrelated or hidden entries returned: %s", raw)
				}
			} else if len(mem) != 1 || mem[0].ID != memoryExtensionIDPrefix+tc.want {
				t.Fatalf("tag %q: %s", tc.tag, raw)
			}
		})
	}
	// An explicit category filter does not grant the category. Once granted, the mapped category is searchable.
	if err := s.tagConversation(t.Context(), "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := s.toolEntries(t.Context(), "qa-machine", "qa-main", "decisions_query", json.RawMessage(`{"tag":"FINANCE workflow"}`))
	if err != nil {
		t.Fatal(err)
	}
	if mem, _ := parseRecalledMemory(t, raw); len(mem) != 2 || mem[0].ID != memoryExtensionIDPrefix+"qa-finance" || mem[1].ID != memoryExtensionIDPrefix+"qa-workflow" {
		t.Fatalf("category recall: %s", raw)
	}
	for _, args := range []string{`{"tag":"workflow","by":"user"}`, `{"tag":"workflow","trust":"user_verbatim"}`, `{"tag":"workflow","status":"superseded"}`} {
		raw, err := s.toolEntries(t.Context(), "qa-machine", "qa-main", "decisions_query", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		if mem, omitted := parseRecalledMemory(t, raw); len(mem) != 0 || omitted != "ledger_filters" {
			t.Fatalf("filter semantics: %s", raw)
		}
	}
}

// decisions_query carries the memory extension's entries in its memory field: the main space's and general ones, on the first page only, and none when a filter the extension's entries have no field for is asked.
func TestDecisionsQueryMemoryField(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatch{Entries: extQAEntries(), Tagged: true}}
	main := entryQAMain
	main.Type = "decision"
	ledger := &entriesMemStore{infoCategoryMemStore: st, entries: []proto.AssistantEntry{main}}
	s.setStore(func() Store { return ledger })
	memory := func(args string) string {
		t.Helper()
		raw, err := s.toolEntries(ctx, "qa-machine", "qa-main", "decisions_query", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Entries       []proto.AssistantEntry `json:"entries"`
			Memory        []recalledMemory       `json:"memory"`
			MemoryOmitted string                 `json:"memory_omitted"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Entries == nil {
			t.Fatalf("decisions_query = %s (%v)", raw, err)
		}
		wantOmitted := args == `{"by":"user"}` || args == `{"trust":"user_verbatim"}` || args == `{"status":"superseded"}`
		if (out.MemoryOmitted == "ledger_filters") != wantOmitted {
			t.Errorf("%s: memory_omitted = %q", args, out.MemoryOmitted)
		}
		var ids []string
		for _, m := range out.Memory {
			if m.Text == "" {
				t.Errorf("an entry without its text: %+v", m)
			}
			ids = append(ids, m.ID)
		}
		return strings.Join(ids, ",")
	}
	want := extID(extQAPlain) + "," + extID(extQAMain)
	for _, args := range []string{`{}`, `{"status":"active"}`} {
		if got := memory(args); got != want {
			t.Errorf("%s: memory = %s, want %s", args, got, want)
		}
	}
	for _, args := range []string{`{"by":"user"}`, `{"trust":"user_verbatim"}`, `{"status":"superseded"}`} {
		if got := memory(args); got != "" {
			t.Errorf("%s: memory = %s, want none", args, got)
		}
	}
}

// A main-space conversation's context carries the standing section on the owner's computer, never the finance entry from qa-finance, and nothing on another computer.
func TestContextStandingMemory(t *testing.T) {
	ctx := context.Background()
	s, _ := memoryExtensionService(t, true)
	got := s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-main"}).Text
	if !strings.Contains(got, extQAMain.Text) || strings.Contains(got, extQAFinance.Text) {
		t.Errorf("context = %q", got)
	}
	if got := s.Context(ctx, ContextParams{MachineID: "qa-other", SessionID: "qa-main"}).Text; strings.Contains(got, extQAMain.Text) {
		t.Errorf("another computer = %q", got)
	}
}

func TestMemoryExtensionStandingOnlyStanding(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	named := extQAPlain
	named.Standing = false
	src.batch.Entries = qaSourceEntries(named, extQAMain)
	a, err := s.standingMemory(ctx, "qa-main")
	if err != nil || !slices.Equal(entryIDList(a.Entries), []string{extID(extQAMain)}) {
		t.Errorf("standing = %s (%v), want only the standing entry", entryIDList(a.Entries), err)
	}
	if got := s.standingMemorySection(ctx, "qa-machine", "qa-main"); strings.Contains(got, named.Text) || !strings.Contains(got, extQAMain.Text) {
		t.Errorf("standing section = %q", got)
	}
	var ids []string
	for _, m := range s.recallExtensionMemory(ctx, "qa-main", "", "") {
		ids = append(ids, m.ID)
	}
	if got, want := strings.Join(ids, ","), extID(named)+","+extID(extQAMain); got != want {
		t.Errorf("recall = %s, want %s", got, want)
	}
}

// The main conversation's standing context: the main space's and general standing entries, never the finance one from qa-finance; nothing on a computer that is not the owner's, and nothing without a source or when it failed.
func TestStandingMemorySection(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	got := s.standingMemorySection(ctx, "qa-machine", "qa-main")
	if !strings.Contains(got, extQAPlain.Text) || !strings.Contains(got, extQAMain.Text) || strings.Contains(got, extQAFinance.Text) ||
		strings.Contains(got, extQAFinanceUntagged.Text) || strings.Contains(got, extQAUnknown.Text) {
		t.Errorf("main standing = %q", got)
	}
	if got := s.withStandingMemory(ctx, "qa-machine", "qa-main", "- 现在：qa"); !strings.HasPrefix(got, "- 现在：qa\n- ") || !strings.HasSuffix(got, "\n") {
		t.Errorf("after the snapshot = %q", got)
	}
	if got := s.withStandingMemory(ctx, "qa-other", "qa-main", "- 现在：qa"); got != "- 现在：qa" {
		t.Errorf("another computer = %q", got)
	}
	src.batch = memoryExtensionBatch{}
	if got := s.withStandingMemory(ctx, "qa-machine", "qa-main", "- 现在：qa"); got != "- 现在：qa" {
		t.Errorf("no entries = %q", got)
	}
	s.memoryExtension = &memoryExtensionCache{r: &kbtoolstest.PoolReader{Out: []extmgr.MemorySourceRead{{Extension: "qa-memory", Err: errors.New("no answer in 5s")}}}}
	if got := s.standingMemorySection(ctx, "qa-machine", "qa-main"); got != "" {
		t.Errorf("a failed source = %q", got)
	}
	s.memoryExtension = nil
	if got := s.standingMemorySection(ctx, "qa-machine", "qa-main"); got != "" {
		t.Errorf("no source = %q", got)
	}
}

func TestGoldenStandingMemory(t *testing.T) {
	ctx := context.Background()
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		s, f, _, _ := memoryAssembleService(t)
		f.mu.Lock()
		f.hello.Locale = locale
		f.mu.Unlock()
		s.memoryEntries = &memEntrySource{}
		s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatch{Entries: extQAEntries(), Tagged: true}}
		golden(t, "memory_standing."+locale, s.standingMemorySection(ctx, "qa-machine", "qa-main"))
	}
}

// A recall returns the extension's finance entry only once the conversation carries finance, the one from an unknown space never; a tag keeps the entries that name it.
func TestRecallExtensionMemory(t *testing.T) {
	ctx := context.Background()
	s, _ := memoryExtensionService(t, true)
	ids := func(tag string) string {
		var out []string
		for _, m := range s.recallExtensionMemory(ctx, "qa-main", tag, "") {
			out = append(out, m.ID)
		}
		return strings.Join(out, ",")
	}
	if got, want := ids(""), extID(extQAPlain)+","+extID(extQAMain); got != want {
		t.Errorf("without finance = %s, want %s", got, want)
	}
	if got := ids("envelope"); got != "" {
		t.Errorf("a finance tag without finance = %s", got)
	}
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	if got := ids(""); !strings.Contains(got, extID(extQAFinance)) || strings.Contains(got, extID(extQAUnknown)) {
		t.Errorf("with finance = %s", got)
	}
	if got, want := ids("Envelope"), extID(extQAFinance); got != want {
		t.Errorf("tag = %s, want %s", got, want)
	}
}

func TestAgentStartMemory(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	query := "qa: prepare the quarterly budget envelope totals and the weekly report bullet points"
	got := s.agentStartMemory(ctx, "qa-machine", query)
	if !strings.Contains(got, extQAMain.Text) || strings.Contains(got, extQAFinance.Text) || strings.Contains(got, extQAFinanceUntagged.Text) || s.agentStartMemory(ctx, "qa-other", query) != "" {
		t.Errorf("agent start = %q; another computer may have received memory", got)
	}
	if got := s.withProjectContextForTodo(ctx, "qa-machine", "", "", Todo{}, query); !strings.HasSuffix(got, "\n\n"+query) || !strings.Contains(got, extQAMain.Text) {
		t.Errorf("first message = %q", got)
	}
	setSettings(t, s, func(v *Settings) { v.MemoryApplicability, v.MemoryHandoffStanding = ptr(true), ptr(true) })
	src.batch.Entries = append(src.batch.Entries, qaSourceEntries(wire.MemoryEntry{ID: "ext-agent-big-a", Text: strings.Repeat("a", 4096), Standing: true},
		wire.MemoryEntry{ID: "ext-agent-big-b", Text: strings.Repeat("a", 4096), Standing: true})...)
	if got := s.agentStartMemory(ctx, "qa-machine", "an unrelated task"); !strings.Contains(got, extQAPlain.Text) || !strings.Contains(got, extQAMain.Text) || strings.Contains(got, extQAFinance.Text) || strings.Count(got, strings.Repeat("a", 4096)) != 2 || !strings.Contains(fmt.Sprint(src.logs), "[handoff_rules] over threshold role=worker scene=dev_agent_handoff") {
		t.Errorf("standing agent start = %q, logs = %v", got, src.logs)
	}
}

// The Inbox's helper is given the general entries the item bears on under the extension's name, never a sensitive one.
func TestInboxMemoryContext(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	src.batch.Names = []string{"QA Memory"}
	blocks := s.inboxMemoryContext(ctx, "qa: can you send the quarterly budget envelope totals, and the weekly report bullet points")
	if len(blocks) != 1 || blocks[0].Name != "QA Memory" || blocks[0].Text != "- "+extQAMain.Text {
		t.Errorf("Inbox = %+v", blocks)
	}
	src.batch = memoryExtensionBatch{}
	if blocks := s.inboxMemoryContext(ctx, "qa: the weekly report bullet points"); len(blocks) != 0 {
		t.Errorf("no entries = %+v", blocks)
	}
}

// A targeted recall reaches the last page of a large source after it passes through mapping, the shared cache and the public tool handler. The output budget is applied after the tag match, not to a prefix of the source.
func TestDecisionsQueryMemoryBeyondFirstThousand(t *testing.T) {
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	var pages []wire.MemoryEntriesResult
	for start := 0; start < 24001; start += 200 {
		page := wire.MemoryEntriesResult{Tagged: true}
		for i := start; i < min(start+200, 24001); i++ {
			e := wire.MemoryEntry{ID: fmt.Sprintf("qa-%d", i), Text: "qa: unrelated filler", Status: "active"}
			if i == 24000 {
				e.Text, e.Subjects = "qa: late project entry", []string{"qa-late-project"}
			}
			page.Entries = append(page.Entries, e)
		}
		pages = append(pages, page)
	}
	s.memoryExtension = &memoryExtensionCache{r: &kbtoolstest.PoolReader{Out: []extmgr.MemorySourceRead{{Pages: pages}}}}
	raw, err := s.toolEntries(t.Context(), "qa-machine", "qa-main", "decisions_query", json.RawMessage(`{"tag":"qa-late-project"}`))
	if err != nil {
		t.Fatal(err)
	}
	if mem, _ := parseRecalledMemory(t, raw); len(mem) != 1 || mem[0].ID != memoryExtensionIDPrefix+"qa-24000" {
		t.Fatalf("late entry not recalled: %s", raw)
	}
}

// decisions_query ranks full-term matches first, backfills remaining budget by multi-term hit count, subject weight and entry rank, skips entries that would exceed memoryRecallMax, and never leaks sensitive entries.
func TestDecisionsQueryMemoryRankedFallbackAndBudget(t *testing.T) {
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-full", Text: "qa: deploy atlas rollback checklist", Subjects: []string{"atlas"}, Rank: 400, Status: "active"},
		{ID: "qa-two-high", Text: "qa: deploy atlas notes", Subjects: []string{"atlas"}, Rank: 900, Status: "active"},
		{ID: "qa-two-low", Text: "qa: deploy atlas legacy", Rank: 200, Status: "active"},
		{ID: "qa-one-high", Text: "qa: rollback procedure", Rank: 850, Status: "active"},
		{ID: "qa-huge", Text: "qa: atlas " + strings.Repeat("x", memoryRecallMax), Subjects: []string{"atlas"}, Rank: 999, Status: "active"},
		{ID: "qa-sensitive", Text: "qa: deploy atlas rollback secret", Subjects: []string{"atlas"}, Categories: []string{categoryFinance}, OriginSpace: "qa-finance", Rank: 999, Status: "active"},
	}}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionTestBatch([]wire.MemoryEntriesResult{page})}
	raw, err := s.toolEntries(t.Context(), "qa-machine", "qa-main", "decisions_query", json.RawMessage(`{"tag":"atlas deploy rollback"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := parseRecalledMemoryIDs(t, raw)
	want := []string{"qa-full", "qa-two-high", "qa-two-low", "qa-one-high"}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v (raw=%s)", got, want, raw)
	}
}

func parseRecalledMemory(t *testing.T, raw string) ([]recalledMemory, string) {
	t.Helper()
	var out struct {
		Memory        []recalledMemory `json:"memory"`
		MemoryOmitted string           `json:"memory_omitted"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal decisions_query output %q: %v", raw, err)
	}
	return out.Memory, out.MemoryOmitted
}

func parseRecalledMemoryIDs(t *testing.T, raw string) ([]string, string) {
	t.Helper()
	mem, omitted := parseRecalledMemory(t, raw)
	ids := make([]string, len(mem))
	for i, m := range mem {
		ids[i] = strings.TrimPrefix(m.ID, memoryExtensionIDPrefix)
	}
	return ids, omitted
}

// End-to-end ledger and project-matching wiring: Context() turnGen/dedup, Ack/RecoveryOnly no-op, and leader project fallback.
func TestContextTurnDedupAndLeaderFallback(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	setSettings(t, s, func(v *Settings) { v.Main = "qa-main"; v.Leaders = []string{"qa-lead"} })
	s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "qa-machine", SessionID: "qa-lead", Space: ""}})
	_ = st.AddInfoCategories(ctx, db.InfoCategoryConversation, "qa-lead", []string{infoNoneTagged}, infoTaggedByModel, "")
	setDirections(t, s, map[string]*directionowner.Direction{"qa-lead": {Project: "proj-alpha"}})
	page, portrait := kbtoolstest.DirectionPage()
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionTestBatch([]wire.MemoryEntriesResult{page})}
	queryIDs := func(session, args string) []string {
		t.Helper()
		raw, err := s.toolEntries(ctx, "qa-machine", session, "decisions_query", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		ids, _ := parseRecalledMemoryIDs(t, raw)
		return ids
	}
	for _, channel := range []string{"portrait", "life", "people", "all"} {
		got := queryIDs("qa-lead", fmt.Sprintf(`{"channel":%q,"limit":1}`, channel))
		if !slices.Contains(got, portrait) || (channel == "all") != slices.Contains(got, "qa-beta") {
			t.Fatalf("leader %s: %v", channel, got)
		}
	}
	if got := queryIDs("qa-lead", `{"channel":"auto"}`); slices.Contains(got, portrait) || slices.Contains(got, "qa-beta") {
		t.Fatalf("bound auto: %v", got)
	}
	// Leader fallback before Context(): excludes qa-beta, boosts both bare and prefix proj-alpha entries above standing.
	if got, want := queryIDs("qa-lead", `{"tag":"deploy"}`), []string{"qa-ent", "qa-alpha-pref", "qa-stand", "qa-global"}; !slices.Equal(got, want) {
		t.Fatalf("leader auto-fallback recall = %v, want %v", got, want)
	}
	// Main chat without explicit project does not infer a project and keeps qa-beta.
	if got := queryIDs("qa-main", `{"tag":"deploy"}`); !slices.Contains(got, "qa-beta") {
		t.Fatalf("main recall unexpectedly excluded qa-beta: %v", got)
	}
	// Main Context seeds only standing memory. Ack and RecoveryOnly preserve the turn generation.
	s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: "check proj-alpha"})
	s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Ack: []assistantwire.ViewErrorReceipt{{ItemID: "v1"}}})
	s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-main", RecoveryOnly: true, RecoveryID: "r1"})
	if gen := s.live.turnRecall.SessionGen("qa-main"); gen != 1 {
		t.Fatalf("main turnGen = %d, want 1", gen)
	}
	if got, want := queryIDs("qa-main", `{"tag":"deploy"}`), []string{"qa-beta", "qa-ent", "qa-alpha-pref", "qa-global"}; !slices.Equal(got, want) {
		t.Fatalf("main turn 1 recall = %v, want %v", got, want)
	}
	if got := queryIDs("qa-main", `{"tag":"deploy"}`); len(got) != 0 {
		t.Fatalf("main turn 1 repeat recall = %v, want empty", got)
	}
	// Next Context() increments turnGen and resets turn dedup while re-seeding standing.
	s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: "general status"})
	if gen := s.live.turnRecall.SessionGen("qa-main"); gen != 2 {
		t.Fatalf("main turn 2 gen = %d, want 2", gen)
	}
	if got := queryIDs("qa-main", `{"tag":"deploy"}`); slices.Contains(got, "qa-stand") || !slices.Contains(got, "qa-beta") {
		t.Fatalf("main turn 2 recall = %v", got)
	}
	// Leader Context() delivers standing + leader project (bare & prefix); decisions_query skips them and excludes qa-beta.
	s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-lead"})
	if got, want := queryIDs("qa-lead", `{"tag":"deploy"}`), []string{"qa-global"}; !slices.Equal(got, want) {
		t.Fatalf("leader turn 1 recall = %v, want %v", got, want)
	}
}

// Rulebooks key the turn's dedup as the memory sections check it (normalizeMemoryLine). A leader reads its own, the personal rules only on the owner's computer (ownersPersonal) and the project's while its direction is open. The direct main conversation starts with the general ones, from the ledger alone (no extension answers here) and after a clear too; a side chat, another computer and the standard profile do not.
func TestLeaderRulebooksKeyTheTurnAsTheMemorySections(t *testing.T) {
	ctx := context.Background()
	s, f, st, _ := memoryAssembleService(t)
	f.setSessions("qa-machine", proto.Session{SessionID: "qa-lead", MachineID: "qa-machine", Assistant: true, Status: proto.StatusIdle})
	if _, err := s.makeDirection(ctx, "qa-lead", "", "", ""); err != nil {
		t.Fatal(err)
	}
	leader, mainOnly := assistantwire.RulebookAudience{Roles: []string{"leader"}, InjectSnapshot: true}, assistantwire.RulebookAudience{Roles: []string{"main"}, InjectSnapshot: true}
	alphaOnly := assistantwire.RulebookAudience{Roles: []string{"leader"}, Project: "proj-alpha", InjectSnapshot: true}
	setSettings(t, s, func(v *Settings) {
		v.Main, v.Rulebooks = "qa-main", []assistantwire.RulebookConfig{{Slug: "lead", Title: "Lead", Audience: leader}, {Slug: "alpha", Title: "Alpha", Audience: alphaOnly}, {Slug: "general", Title: "General", Audience: mainOnly}}
	})
	rule := func(id, book, text string) proto.AssistantEntry {
		return proto.AssistantEntry{ID: proto.AssistantEntryID(id), Type: "rule", Status: "active", Text: text, Rule: &proto.AssistantEntryRule{Rulebook: book, Key: id}}
	}
	review, own, alpha, general := rule("qa-review", "lead", "Check  the REVIEW\n date."), rule("qa-own", "lead", "An  OWN rule."), rule("qa-alpha", "alpha", "An ALPHA  rule."), rule("qa-general", "general", "qa: a general rule.")
	review.Rule.CompactText, own.Scope.Personal = "**Review**  FIRST", true
	entries, ended := []proto.AssistantEntry{review, own, alpha, general}, time.Now()
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st, entries: entries} })
	for _, c := range []struct {
		machine        string
		endedAt        *time.Time
		personal, proj bool
	}{{"qa-machine", nil, true, true}, {"other-box", nil, false, true}, {"qa-machine", &ended, true, false}} {
		editDirections(t, s, func(m map[string]*directionowner.Direction) {
			m["qa-lead"].Project, m["qa-lead"].EndedAt = "proj-alpha", c.endedAt
		})
		dedup := memrecall.NewTurnDedup()
		text := s.rulebooks().LeaderSection(ctx, c.machine, "qa-lead", dedup, s.ownersPersonal, normalizeMemoryLine)
		for key, want := range map[[2]string]bool{{"qa-review", ""}: true, {"", normalizeMemoryLine(review.Text)}: true, {"", normalizeMemoryLine(review.Rule.CompactText)}: true,
			{"qa-own", ""}: c.personal, {"", normalizeMemoryLine(own.Text)}: c.personal, {"qa-alpha", ""}: c.proj, {"", normalizeMemoryLine(alpha.Text)}: c.proj} {
			if dedup.Has(key[0], key[1]) != want {
				t.Errorf("%s, direction ended %v: dedup has %q is %v, want %v:\n%s", c.machine, c.endedAt != nil, key, !want, want, text)
			}
		}
	}
	kbtoolstest.CheckMainRuleProfiles(t, general.Text, func(primary, direct bool, machine, session string, cleared bool) string {
		s.setMemorySources(&kbtoolstest.SceneReader{Configured: primary})
		setSettings(t, s, func(v *Settings) {
			v.OrchestrationPolicy = map[bool]string{true: orchestrationAutonomous, false: orchestrationGuided}[direct]
		})
		return s.Context(context.WithValue(ctx, directionClearFirstTurnKey{}, cleared), ContextParams{MachineID: machine, SessionID: session}).Text
	})
}

// Project recall excludes other scope:project tags, boosts matching ones and leaves global entries unchanged.
func TestRecallExtensionMemoryProjectFilteringAndBoost(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })

	idsOf := func(tag, project string) []string {
		var ids []string
		for _, m := range s.recallExtensionMemory(ctx, "qa-main", tag, project) {
			ids = append(ids, strings.TrimPrefix(m.ID, memoryExtensionIDPrefix))
		}
		return ids
	}

	kbtoolstest.AssertProjectRecall(t, func(page wire.MemoryEntriesResult) {
		s.memoryExtension = &memExtensionSource{batch: memoryExtensionTestBatch([]wire.MemoryEntriesResult{page})}
	}, idsOf)
}

// End-to-end project forwarding through params, tool schema and mcpCall without weakening visibility.
func TestDecisionsQueryProjectEndToEnd(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-beta", Text: "qa: deploy beta service", Subjects: []string{"scope:project:beta"}, Rank: 950, Status: "active"},
		{ID: "qa-global", Text: "qa: deploy global standard", Subjects: []string{"scope:global"}, Rank: 900, Status: "active"},
		{ID: "qa-alpha", Text: "qa: deploy alpha service", Subjects: []string{"scope:project:alpha"}, Rank: 800, Status: "active"},
		{ID: "qa-alpha-secret", Text: "qa: deploy alpha finance rule", Subjects: []string{"scope:project:alpha"}, Categories: []string{categoryFinance}, OriginSpace: "qa-finance", Rank: 990, Status: "active"},
	}}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionTestBatch([]wire.MemoryEntriesResult{page})}
	check := func(args, omission string, want ...string) {
		t.Helper()
		raw, err := s.toolEntries(ctx, "qa-machine", "qa-main", "decisions_query", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		if ids, omitted := parseRecalledMemoryIDs(t, raw); !slices.Equal(ids, want) || omitted != omission {
			t.Fatalf("%s: %v omitted=%q want %v %q", args, ids, omitted, want, omission)
		}
	}
	check(`{"tag":"deploy","project":"  Alpha  "}`, "", "qa-alpha", "qa-global")
	check(`{"project":"alpha"}`, "", "qa-alpha", "qa-global")
	check(`{"scope":{"project":["global","alpha"]}}`, "", "qa-alpha", "qa-global")
	check(`{"tag":"deploy","project":"alpha","by":"user"}`, "ledger_filters")
	// Full MCP call dispatch via mcpCall -> Tool -> runTool -> toolEntries forwards project end-to-end.
	res := s.mcpCall(ctx, "qa-machine", "qa-main", "decisions_query", json.RawMessage(`{"tag":"deploy","project":"alpha"}`), true)
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("unexpected mcpCall result: %+v", res)
	}
	if ids, omitted := parseRecalledMemoryIDs(t, res.Content[0].Text); !slices.Equal(ids, []string{"qa-alpha", "qa-global"}) || omitted != "" {
		t.Fatalf("mcpCall(decisions_query) = %v omitted=%q (raw=%s)", ids, omitted, res.Content[0].Text)
	}
	// Once conversation carries finance, the sensitive alpha entry becomes eligible while beta stays excluded.
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	check(`{"tag":"deploy","project":"alpha"}`, "", "qa-alpha-secret", "qa-alpha", "qa-global")
}

func TestDecisionsQuerySensitivePortraits(t *testing.T) {
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	var cards []wire.MemoryEntry
	for _, cat := range infoCategories {
		id := "portrait:cat:" + cat + ":example"
		cards = append(cards, wire.MemoryEntry{ID: id, Text: "restricted " + cat, Categories: []string{cat}, Subjects: []string{"track:portrait"}, OriginSpace: "qa-plain", Status: "active", Standing: false, Rank: 620})
	}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionTestBatch(qaMemoryPage(cards...))}
	query := func() []string {
		raw, err := s.toolEntries(t.Context(), "qa-machine", "qa-main", "decisions_query", json.RawMessage(`{"channel":"portrait"}`))
		if err != nil {
			t.Fatal(err)
		}
		ids, _ := parseRecalledMemoryIDs(t, raw)
		return ids
	}
	if got := query(); len(got) != 0 {
		t.Fatal(got)
	}
	if err := s.tagConversation(t.Context(), "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	if got := query(); !slices.Equal(got, []string{"portrait:cat:finance:example"}) {
		t.Fatal(got)
	}
	if err := s.tagConversation(t.Context(), "qa-main", infoCategories, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	// Tagging a conversation does not grant access to health memory.
	if got := query(); len(got) != len(cards)-1 || slices.Contains(got, "portrait:cat:health:example") {
		t.Fatalf("granted categories: %v", got)
	}
	if got := s.standingMemorySection(t.Context(), "qa-machine", "qa-main"); strings.Contains(got, "restricted") {
		t.Fatal("sensitive portrait entered standing memory")
	}
}

func TestMemorySceneProviderAndTool(t *testing.T) {
	s, _, st, _ := memoryAssembleService(t)
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	r := &kbtoolstest.SceneReader{Scene: []extmgr.MemorySourceRead{{Extension: "qa", SceneMatched: true, Pages: qaMemoryPage(
		wire.MemoryEntry{ID: "answer", Layer: "stance", Domain: "work", Text: "verify assumptions", Topic: "milestone", Status: "active", SpeakerVerified: proto.Bool(false)},
		wire.MemoryEntry{ID: "unrelated", Layer: "fact", Domain: "health", Text: "private example", Topic: "milestone", Status: "active"},
		wire.MemoryEntry{ID: "elsewhere", Layer: "stance", Domain: "work", Text: "outside project", Topic: "milestone", Status: "active", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "other"}}}},
	)}}}
	s.setMemorySources(r)
	p := ContextParams{MachineID: "qa-machine", SessionID: "qa-plain-1", Query: "checkpoint"}
	text := s.Context(t.Context(), p).Text
	if !strings.Contains(text, "verify assumptions") || strings.Contains(text, "private example") || strings.Contains(text, "outside project") {
		t.Fatal(text)
	}
	// Start a new turn without the topic. A tool can now retrieve the same item.
	s.Context(t.Context(), ContextParams{MachineID: p.MachineID, SessionID: p.SessionID})
	got, err := s.toolEntries(t.Context(), p.MachineID, p.SessionID, "decisions_query", json.RawMessage(`{"domain":"work","layers":["stance"],"project":"demo","tag":"checkpoint"}`))
	if err != nil || !strings.Contains(got, "verify assumptions") || strings.Contains(got, "outside project") || strings.Contains(got, "private example") {
		t.Fatal(err, got)
	}
	task := PlanTask{Title: entryQAMain.Text, Origin: "qa-main", OwnerStarted: true}
	s.handOffMemory(t.Context(), task, p.MachineID)
	r.Configured = true
	if local := s.handOffMemory(t.Context(), task, p.MachineID); !slices.Contains(entryIDList(local.Entries), string(entryQAMain.ID)) || len(r.Asked) != 2 {
		t.Fatalf("handoff: %+v, reads: %v", local.Entries, r.Asked)
	}
	if !strings.Contains(s.Context(t.Context(), p).Text, "verify assumptions") || len(r.Asked) != 3 || r.Budget <= 350*time.Millisecond || r.Budget > 1500*time.Millisecond ||
		r.Asked[0].Space != "qa-plain" || r.Asked[0].Domain != "work" || r.Asked[0].Query != "checkpoint" || !slices.Contains(r.Asked[0].Layers, "stance") ||
		!slices.Equal(r.Asked[1].Projects, []string{"demo"}) || !slices.Equal(r.Asked[1].Layers, []string{"stance"}) ||
		r.Asked[2].Space != "qa-plain" || r.Asked[2].Query != "checkpoint" {
		t.Fatalf("unexpected scene reads for legacy and scoped recall: %+v", r.Asked)
	}
}

func TestMemoryMainWorkStandingIgnoresEmptyWhere(t *testing.T) {
	s, src := memoryExtensionService(t, true)
	for _, w := range []*wire.MemoryWhere{nil, {Mode: "any"}, {Mode: "unstated"}} {
		src.batch.Entries = qaSourceEntries(wire.MemoryEntry{ID: "example", Text: "work-only", Domain: "work", OriginSpace: "qa-plain", Standing: true, Where: w})
		a, err := s.standingMemory(t.Context(), "qa-main")
		if err != nil || len(a.Entries) != 0 {
			t.Fatal(w, a, err)
		}
	}
}

func TestMemoryStandingOutwardSkipsSource(t *testing.T) {
	s, src := memoryExtensionService(t, true)
	if got := s.standingMemorySection(withOutwardReader(t.Context()), "qa-machine", "qa-main"); got != "" || len(src.asked) != 0 {
		t.Fatal(got, src.asked)
	}
}

func TestLongContextOffAndSharedDeadline(t *testing.T) {
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	setSettings(t, s, func(v *Settings) { v.Main = "qa-main" })
	spaceSupervised(s, "qa-space", "qa-lead")
	ctx := t.Context()
	if !s.supervisionRoleOf(ctx, "qa-lead").IsLeader() {
		t.Fatal("the lead has no active seat")
	}
	tools := func() string {
		return string(standingJSON(t, s.sessionMCPTools(ctx, "qa-machine", "worker", false, false)))
	}
	before, puts, r := tools(), st.Puts(), &kbtoolstest.TurnReader{}
	s.ext = r
	s.setMemorySources(r)
	turn := func(id string, direct bool) string {
		var injected []proto.TurnMemoryInjection
		text := s.longContext(ctx, ContextParams{MachineID: "qa-machine", SessionID: id, Query: "deliver"}, "fixed snapshot", memrecall.NewTurnDedup(), direct, true, &injected)
		if !r.Configured && len(injected) != 0 {
			t.Fatal("disabled writer reported injections")
		}
		return text
	}
	if turn("qa-main", true) != "fixed snapshot" || turn("qa-main", false) != "fixed snapshot" || turn("qa-lead", false) != "fixed snapshot" {
		t.Fatal("disabled context changed")
	}
	task := PlanTask{Origin: "qa-main", Title: "deliver"}
	if got := s.handOffMemory(ctx, task, "qa-machine").dispatch.Slot(); got != "" {
		t.Fatal(got)
	}
	if tools() != before || st.Puts() != puts {
		t.Fatal("disabled engine changed tool discovery or wrote settings")
	}
	r.Configured = true
	s.handOffMemory(ctx, task, "other-machine")
	if len(r.Asked)+r.Primary != 0 {
		t.Fatal("disabled or unauthorized engine called")
	}
	kbtoolstest.AssertTurnDeadline(t, r, func() string { return turn("qa-main", false) })
}

func TestLeaderDynamicTurn(t *testing.T) {
	s, _ := notesEnv(t)
	s.noteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: "server", SessionID: "conv_lead"}})
	r := &kbtoolstest.TurnReader{}
	s.ext = r
	s.setMemorySources(r)
	kbtoolstest.AssertLeaderTurn(t, r, kbEng(t, s), func(q string) string {
		return s.longContext(t.Context(), ContextParams{MachineID: "server", SessionID: "conv_lead", Query: q}, "", memrecall.NewTurnDedup(), true, true)
	})
}

func TestLeaderPendingClassificationRecall(t *testing.T) {
	const sid = "qa-lead"
	const query = "orchard irrigation schedule"
	for _, tc := range []struct {
		name, space, query string
		cats               []string
		local              bool
		want               bool
	}{
		{"confirmed", "", query, []string{infoNoneTagged}, false, true},
		{"unconfigured fallback", "", query, []string{infoNoneTagged}, false, true},
		{"never classified", "", query, nil, false, false},
		{"sensitive history", "", query, []string{infoNoneTagged, categoryFinance}, false, false},
		{"sensitive history loopback", "", query, []string{infoNoneTagged, categoryFinance}, true, true},
		{"private space", "qa-space", query, []string{infoNoneTagged}, false, false},
		{"sensitive query", "", "orchard irrigation medical diagnosis", []string{infoNoneTagged}, false, false},
		{"credential", "", "orchard irrigation access token", []string{infoNoneTagged}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}}
			s := newKBServiceOn(t, claudeMDHub(Device{ID: "server", Name: "Server", Kind: "local"}), st)
			spaceSupervised(s, "qa-space", sid)
			if tc.space != "" {
				privateSpace(s, tc.space)
			}
			s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: sid, Space: tc.space}})
			if !s.supervisionRoleOf(ctx, sid).IsLeader() {
				t.Fatal("expected an active leader before testing recall")
			}
			if len(tc.cats) > 0 {
				if err := st.AddInfoCategories(ctx, db.InfoCategoryConversation, sid, tc.cats, infoTaggedByModel, ""); err != nil {
					t.Fatal(err)
				}
			}
			s.infoTagWaiting.Set(sid, true)
			r := &kbtoolstest.TurnReader{}
			r.Configured = true
			r.Local = tc.local
			s.ext = r
			s.setMemorySources(r)
			kbtoolstest.SeedLeaderRecall(t, kbEng(t, s))
			p := ContextParams{MachineID: "server", SessionID: sid, Query: tc.query}
			if tc.name == "unconfigured fallback" {
				t.Setenv("PERSONA_MEMORY_NARROW_LOCAL_KB", "1")
				r.Configured = false
				if text := s.longContext(ctx, p, "", memrecall.NewTurnDedup(), true, true); !strings.Contains(text, "Thursday") || r.Primary != 0 {
					t.Fatalf("fallback=%q reads=%d", text, r.Primary)
				}
				return
			}
			text, _ := s.mainFactsSection(ctx, p, "", memrecall.NewTurnDedup())
			if (r.Primary == 1) != tc.want || strings.Contains(text, "Thursday") != tc.want || !s.infoTagWaiting.Has(sid) {
				t.Fatalf("reads=%d section=%q waiting=%t", r.Primary, text, s.infoTagWaiting.Has(sid))
			}
		})
	}
}
