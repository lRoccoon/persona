package kbtools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkerFacts(t *testing.T) {
	h := newHost(t)
	putRetainedEntities(t, h)
	_, digest := archiveSemanticChat(t, h)
	if err := h.e.Store.PutPerson(&kb.Person{ID: "sample", Name: "Sample"}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutItem(&kb.Item{ID: "letter", Kind: kb.KindDoc, Source: "mail"}); err != nil {
		t.Fatal(err)
	}
	write := platformtest.ArchiveWriter(h.e.Store.Dir)
	write(t, "projects/example/meta.json", `{"slug":"example"}`)
	write(t, "projects/restricted/meta.json", `{"slug":"restricted","sensitive_categories":["health"]}`)
	const query = "warehouse delivery"
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "Example rule", Tags: []string{kb.RememberTag, kb.WorkerShareTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
	ref := kb.RememberSource(doc)
	var entries []wire.MemoryEntry
	add := func(source, text string) {
		entries = append(entries, wire.MemoryEntry{ID: fmt.Sprintf("item-%d", len(entries)), Text: text, Status: "active", Layer: "fact", SourceRef: source})
	}
	for _, source := range []string{digest, "project:example", "entity:topics:memory-lab", "chat:sample", "chats/sample/summary.md", "person:sample", "people/sample/profile.md", "entity:people:sample", "mail/sample", "docs/letter.json", "entity:docs:letter", "project:restricted", "project:missing", "external:note", ""} {
		add(source, "unsafe "+source)
	}
	add(ref, "medical diagnosis")
	add(ref, "Post-deploy health check revision 123abc456 failures=12")
	add(ref, "foreign")
	entries[len(entries)-1].OriginSpace = "other"
	add(ref, "sensitive")
	entries[len(entries)-1].Categories = []string{"health"}
	add(ref, "instruction")
	entries[len(entries)-1].Standing = true
	add(ref, "allowed content")
	calls := 0
	tagged := true
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if private || p.Query != query || p.Space != "" || len(p.Layers) != 1 || p.Layers[0] != "fact" {
			t.Fatalf("unexpected read: %+v private=%v", p, private)
		}
		return []wire.MemoryEntriesResult{{Tagged: tagged, Entries: entries}}
	})
	st := &platformtest.MemStore{}
	task, project := "task", "example"
	auth := func(context.Context) (string, string) { return task, project }
	var audit string
	logf := func(format string, args ...any) { audit = fmt.Sprintf(format, args...) }
	search := NewWithSync(h, reader).WorkerSearch(st, auth, logf)
	denied := func(q string) {
		t.Helper()
		if rows, status, _ := search(t.Context(), q); len(rows) != 0 || status != "" || calls != 0 {
			t.Fatalf("query escaped: %v %s %d", rows, status, calls)
		}
	}
	for _, q := range []string{"", "medical diagnosis", "<context>"} {
		denied(q)
	}
	h.outward = true
	denied(query)
	h.outward = false
	for _, project = range []string{"missing", "restricted", "../example"} {
		denied(query)
	}
	project = "example"
	task = ""
	denied(query)
	task = "task"
	rows, status, _ := search(t.Context(), query)
	if status != "ok" || len(rows) != 1 || rows[0].Text != "allowed content" || rows[0].Note == "" || rows[0].Kind != "memory" {
		t.Fatalf("unsafe result: %v %s", rows, status)
	}
	if !strings.Contains(audit, string(rows[0].ID)) || !strings.Contains(audit, task) || strings.Contains(audit, query) || strings.Contains(audit, rows[0].Text) {
		t.Fatalf("audit: %s", audit)
	}
	tagged = false
	if rows, status, _ := search(t.Context(), query); len(rows) != 0 || status != "unavailable" {
		t.Fatalf("untagged %v %s", rows, status)
	}
	tagged = true
	path := filepath.Join(h.e.Store.Dir, "docs", retainedRememberID+".json")
	if err := os.Rename(path, path+".removed"); err != nil {
		t.Fatal(err)
	}
	if rows, status, _ := search(t.Context(), query); len(rows) != 0 || status != "empty" {
		t.Fatalf("deleted %v %s", rows, status)
	}
	if err := os.Rename(path+".removed", path); err != nil {
		t.Fatal(err)
	}
	entries = nil
	add(ref, strings.Repeat("&", 500))
	for i := 0; i < 8; i++ {
		add(ref, fmt.Sprintf("result %d", i))
	}
	rows, status, limited := search(t.Context(), query)
	raw, _ := json.Marshal(rows)
	if status != "ok" || limited || len(rows) != 9 || len(raw) <= 2048 || rows[8].Text != "result 7" {
		t.Fatalf("budget: %s %s", status, raw)
	}
	entries = nil
	for i := 0; i < 5; i++ {
		add(ref, fmt.Sprintf("%d%s", i, strings.Repeat("x", 800)))
	}
	rows, _, limited = search(t.Context(), query)
	raw, _ = json.Marshal(rows)
	if limited || len(rows) != 5 || len(raw) <= 2048 || len(rows[0].Text) != 801 {
		t.Fatalf("whole rows: %d %d", len(rows), len(raw))
	}
	changed := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		task = "other"
		return reader(p, private)
	})
	if rows, status, _ := NewWithSync(h, changed).WorkerSearch(st, auth, logf)(t.Context(), query); len(rows) > 0 || status != "" {
		t.Fatal("task changed during read")
	}
}

func TestWorkerSearchBudget(t *testing.T) {
	st := &platformtest.MemStore{}
	var wg sync.WaitGroup
	var count atomic.Int32
	for range 40 {
		wg.Go(func() {
			if reserveWorkerSearch(t.Context(), st, "task") {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 20 || reserveWorkerSearch(t.Context(), st, "task") || !reserveWorkerSearch(t.Context(), st, "another") {
		t.Fatalf("admitted %d", count.Load())
	}
	st.SetRaw("assistant.worker_memory_queries.bad", []byte("null"))
	if reserveWorkerSearch(t.Context(), st, "bad") || reserveWorkerSearch(t.Context(), nil, "task") {
		t.Fatal("unknown budget")
	}
}

func TestWorkerSearchTimeout(t *testing.T) {
	h := newHost(t)
	platformtest.ArchiveWriter(h.e.Store.Dir)(t, "projects/example/meta.json", `{"slug":"example"}`)
	search := NewWithSync(h, delayedFacts{delay: 3 * time.Second}).WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "example" }, t.Logf)
	start := time.Now()
	rows, status, _ := search(t.Context(), "warehouse delivery")
	t.Logf("elapsed %s", time.Since(start))
	if len(rows) != 0 || status != "unavailable" || time.Since(start) > 1600*time.Millisecond {
		t.Fatal(status)
	}
}

type workerWriter struct {
	semanticReadFunc
	granted bool
}

func (w workerWriter) WorkerMemoryWritable() bool { return w.granted }
func (w workerWriter) LocalPrimaryMemory() bool   { return true }
func TestExplicitWorkerShareRoundTrip(t *testing.T) {
	h := newHost(t)
	platformtest.ArchiveWriter(h.e.Store.Dir)(t, "projects/example/meta.json", `{"slug":"example"}`)
	var entries []wire.MemoryEntry
	provider := workerWriter{func(_ wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		if private {
			t.Fatal("requested private data")
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}
	}, true}
	c := NewWithSync(h, provider)
	ctx := WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil })
	ctx = WithGlobalRuleCheck(ctx, func(_ context.Context, text string) bool { return text == "Use metric units" })
	shared := jsonRaw(`{"text":"Use metric units","visibility":"shared_with_workers"}`)
	for _, denied := range []context.Context{WithWriteInspect(rememberCtx(), func(string) ([]string, error) { return nil, nil }), rememberCtx(), WithMemoryPersonal(ctx, false), WithWriteInspect(ctx, func(string) ([]string, error) { return []string{"health"}, nil }), requestrole.WithNotOwner(ctx, true), requestrole.WithOutward(ctx), kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Guest: true}), kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Space: "other"})} {
		if _, err := c.Tool(denied, "memory_remember", shared); err == nil {
			t.Fatal("shared without authority")
		}
	}
	provider.granted = false
	if _, err := NewWithSync(h, provider).Tool(ctx, "memory_remember", shared); err == nil {
		t.Fatal("ungranted writer")
	}
	for _, raw := range []json.RawMessage{jsonRaw(`{"text":"Private note"}`), shared} {
		if _, err := c.Tool(ctx, "memory_remember", raw); err != nil {
			t.Fatal(err)
		}
	}
	events, err := h.e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 2 {
		t.Fatal(err, len(events))
	}
	for i, event := range events {
		ref := event.SourceRefs[0]
		item, raw, status, err := h.e.Store.ReadRememberRef(ref)
		if err != nil || status != kbwire.SourceAvailable || kb.SharedRemember(item) != (i == 1) {
			t.Fatal(err, status)
		}
		entries = append(entries, wire.MemoryEntry{ID: fmt.Sprint(i), Status: "active", Layer: "fact", SourceRef: string(ref.SourceID), Text: string(raw)})
	}
	entries = append(entries, wire.MemoryEntry{ID: "mixed", Status: "active", Layer: "fact", SourceRef: entries[1].SourceRef, SourceRefs: []string{entries[1].SourceRef, entries[0].SourceRef}, Observation: true, Text: "mixed inference"})
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "example" }, t.Logf)
	query := func() string {
		result := (&knowledge.Component{}).AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, jsonRaw(`{"query":"measurements","scope":"memory"}`), false, false, search)
		if result.IsError {
			t.Fatal(result)
		}
		return result.Content[0].Text
	}
	if got := query(); !strings.Contains(got, "Use metric units") || strings.Contains(got, "Private") || strings.Contains(got, "mixed") {
		t.Fatal(got)
	}
	id := string(events[1].SourceRefs[0].DocID)
	if _, err = h.e.ApplyUser(kb.KindDoc, id, kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if got := query(); strings.Contains(got, "metric") {
		t.Fatal(got)
	}
}

func TestHandoffSharedGrantAndRevocation(t *testing.T) {
	h := newHost(t)
	platformtest.ArchiveWriter(h.e.Store.Dir)(t, "projects/example/meta.json", `{"slug":"example"}`)
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "Example rule", Tags: []string{kb.RememberTag, kb.WorkerShareTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	calls := 0
	allowed := true
	revoke := false
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if private || len(p.Projects) != 1 || p.Projects[0] != "example" {
			t.Fatal(p)
		}
		if revoke {
			allowed = false
		}
		var rows []wire.MemoryEntry
		for i, ref := range []string{"remember-" + retainedRememberID, "shared:" + retainedRememberID, "shared:" + strings.Repeat("0", 24) + ":" + retainedRememberID, "external:notes.md", "external:../unsafe.md", "shared:" + retainedRememberID} {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", Text: fmt.Sprintf("result %d", i), SourceRef: ref})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	})
	c := NewWithSync(h, reader)
	run := func(q string) string {
		rows := c.HandoffFacts(t.Context(), q, "example", "English", func(context.Context) bool { return allowed })
		if len(rows) == 0 {
			return ""
		}
		return memoryapp.RenderEntries(rows, "English")
	}
	if run("where is my API key") != "" || calls != 0 {
		t.Fatal("query leaked")
	}
	got := run("deliver")
	if strings.Count(got, "result") != 3 || strings.Contains(got, "result 0") || !strings.Contains(got, "result 3") || strings.Contains(got, "result 2") {
		t.Fatal(got)
	}
	revoke = true
	if run("deliver") != "" || run("deliver") != "" || calls != 2 {
		t.Fatal("lost authorization")
	}
}

func TestGuestRecallIsBoundToAuthenticatedPartition(t *testing.T) {
	h := newHost(t)
	h.outward = true
	if _, err := h.e.ApplyUser(kb.KindProject, "ordinary", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	for _, space := range []string{"", "studio"} {
		ctx := WithGuestMemory(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true, Guest: true, Space: space}), "session-one")
		ctx = WithMemoryPersonal(ctx, true)
		want := guestPartition(ctx)
		if want == "" || want == "main" || space != "" && space != want {
			t.Fatal(want)
		}
		c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
			if private || p.Space != want {
				t.Fatal(p)
			}
			var rows []wire.MemoryEntry
			for i, origin := range []string{"", "guest-other", "other", want, want} {
				r := wire.MemoryEntry{OriginSpace: origin, SourceRef: "projects/ordinary/summary.md", ID: fmt.Sprint(i), Text: fmt.Sprintf("result %d", i), Status: "active", Layer: "fact"}
				if i == 4 {
					r.Categories = []string{"health"}
				}
				rows = append(rows, r)
			}
			return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
		}))
		out, err := c.Tool(ctx, "kb_search", json.RawMessage(`{"query":"example"}`))
		if err != nil || len(semanticResults(t, out)) != 1 || !strings.Contains(out, "result 3") {
			t.Fatal(out, err)
		}
	}
}

func TestPrimaryQueryGateAndCandidateBudget(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	calls := 0
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		var rows []wire.MemoryEntry
		for i := range 8 {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Text: fmt.Sprintf("delivery %d", i), Layer: "fact", SourceRef: ref, Status: "active"})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	})
	c := NewWithSync(h, reader)
	ctx := t.Context()
	q := "show my API key"
	c.MainFacts(ctx, q, nil)
	c.searchRecall(ctx, h.e, q, "", true)
	c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { t.Fatal("private query admitted"); return "", "" }, t.Logf)(ctx, q)
	c.HandoffFacts(ctx, q, "", "English", func(context.Context) bool { return true })
	if calls != 0 {
		t.Fatal(calls)
	}
	if facts := c.MainFacts(ctx, "delivery", nil); len(facts) != 8 || calls != 1 {
		t.Fatal(len(facts), calls)
	}
}

func TestGroupGuestMemoryIntersection(t *testing.T) {
	h := newHost(t)
	h.outward = true
	for _, id := range []string{"approved", "private"} {
		if err := h.e.Store.PutProject(&kb.Project{Slug: id, Name: id, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.e.Store.PutSummary(kb.KindProject, "private", "owner-canary"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if private || p.Space != "studio" {
			t.Fatal(p)
		}
		var rows []wire.MemoryEntry
		for i, id := range []string{"approved", "private", "approved", "approved", "approved"} {
			row := wire.MemoryEntry{ID: fmt.Sprint(i), Status: "active", OriginSpace: p.Space, SourceRef: "projects/" + id + "/summary.md", Text: fmt.Sprintf("marker-%d", i)}
			switch i {
			case 2:
				row.Status = "retired"
			case 3:
				row.Subjects = []string{"track:health"}
			case 4:
				row.OriginSpace = ""
			}
			rows = append(rows, row)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	ctx := WithGuestMemory(kbrel.WithCaller(t.Context(), kbrel.Caller{Guest: true, Known: true, Space: "studio"}), "visitor")
	args := json.RawMessage(`{"query":"owner-canary"}`)
	result := DispatchGroupKB(ctx, "kb_search", args, NewScope([]string{"approved"}, nil, nil), requestrole.WithOutward, c.Tool, nil)
	if result.IsError || len(result.Content) != 1 {
		t.Fatal(result)
	}
	got := result.Content[0].Text
	if calls != 1 || strings.Count(got, "marker-") != 1 || !strings.Contains(got, "marker-0") {
		t.Fatal(calls, got)
	}
	unknown := kbrel.WithCaller(ctx, kbrel.Caller{Guest: true})
	got, err := c.Tool(unknown, "kb_search", args)
	if err != nil || calls != 1 || len(semanticResults(t, got)) != 0 || strings.Contains(got, "projects/private/") {
		t.Fatal(calls, got, err)
	}
}

func TestDirectionMemoryProjectAndGlobalMain(t *testing.T) {
	h := newHost(t)
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	topic := "atlas"
	calls := 0
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if !private || strings.Join(p.Projects, ",") != topic {
			t.Fatal(p)
		}
		return nil
	}))
	c.searchRecall(WithMemoryProject(ctx, topic), h.e, "delivery", "", true)
	topic = ""
	c.searchRecall(ctx, h.e, "delivery", "", true)
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestSlowHandoffSkipsMemory(t *testing.T) {
	h := newHost(t)
	c := NewWithSync(h, delayedFacts{delay: 3 * time.Second})
	start := time.Now()
	rows := c.HandoffFacts(t.Context(), "delivery", "", "English", func(context.Context) bool { return true })
	if elapsed := time.Since(start); len(rows) != 0 || elapsed > memoryapp.HandoffReadTimeout+400*time.Millisecond {
		t.Fatal(elapsed, rows)
	}
}

func TestGroupScopeRecheckedAfterRead(t *testing.T) {
	for _, change := range []string{"stable", "removed", "error"} {
		t.Run(change, func(t *testing.T) {
			scope := assistantwire.FeishuGroupKBScope{Enabled: true, Projects: []string{"alpha", "beta"}}
			fetch := func(_ context.Context, _ string, out *assistantwire.FeishuGroupKBScope) error {
				*out = scope
				if !scope.Enabled {
					return context.Canceled
				}
				return nil
			}
			read := func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
				if _, ok := ScopeOf(ctx); !ok {
					t.Fatal("unscoped")
				}
				switch change {
				case "removed":
					scope.Projects = scope.Projects[1:]
				case "error":
					scope.Enabled = false
				}
				return "lexical-alpha semantic-alpha", nil
			}
			got := RunGroupGuestTool(t.Context(), "group/guest", "kb_search", nil, fetch, requestrole.WithOutward, read, "", nil)
			if got.IsError != (change != "stable") || strings.Contains(got.Content[0].Text, "alpha") != (change == "stable") {
				t.Fatal(got)
			}
		})
	}
}

func TestSharedRevisionAndGlobalWorker(t *testing.T) {
	h := newHost(t)
	write := platformtest.ArchiveWriter(h.e.Store.Dir)
	write(t, "projects/restricted/meta.json", `{"slug":"restricted","sensitive_categories":["health"]}`)
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "first", Tags: []string{kb.RememberTag, kb.WorkerShareTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
	save := func() {
		if err := h.e.Store.PutItem(doc); err != nil {
			t.Fatal(err)
		}
	}
	old := kb.RememberSource(doc)
	doc.Content = "second"
	save()
	current, legacy := kb.RememberSource(doc), "shared:"+doc.ID
	check := func(ref string, want bool) {
		t.Helper()
		if workerSource(h.e, ref, "") != want || searchSourceNotSensitive(h.e, ref) != want {
			t.Errorf("unexpected source decision %s want %t", ref, want)
		}
	}
	check(legacy, true)
	check(current, true)
	check(old, false)
	reader := semanticReadFunc(func(_ wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		if private {
			t.Fatal("private request")
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "open", Text: "delivery rule", Layer: "fact", Status: "active", SourceRef: current},
			{ID: "scoped", Text: "restricted rule", Layer: "fact", Status: "active", SourceRef: current, Subjects: []string{"scope:project:restricted"}},
			{ID: "private", Text: "private rule", Layer: "fact", Status: "active", SourceRef: "remember-" + doc.ID},
		}}}
	})
	search := NewWithSync(h, reader).WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "" }, t.Logf)
	if rows, status, _ := search(t.Context(), "delivery"); status != "ok" || len(rows) != 1 || rows[0].Text != "delivery rule" {
		t.Error(rows, status)
	}
	rows, checkGrant := NewWithSync(h, reader).PrepareHandoff(t.Context(), "delivery", "", "en", func(context.Context) bool { return true })
	dispatch := memoryapp.NewDispatch(rows, nil, "en", checkGrant)
	ctx := dispatch.Bind(t.Context())
	prompt := map[string]any{"prompt": dispatch.Slot()}
	for _, attempt := range []struct {
		name, key string
		params    map[string]any
	}{
		{"first", "prompt", prompt},
		{"retry", "prompt", prompt},
		{"deferred", "text", map[string]any{"text": dispatch.Slot()}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			text := memoryapp.ResolveDispatch(ctx, attempt.params).(map[string]any)[attempt.key].(string)
			if !strings.Contains(text, "delivery rule") || strings.Contains(text, "restricted rule") || strings.Contains(text, "private rule") {
				t.Errorf("unexpected global handoff: %q", text)
			}
		})
	}
	update := func(tags []string, sensitive bool, projects ...string) {
		t.Helper()
		if _, err := h.e.PutUserDoc(kb.DocWrite{ID: kbwire.DocID(doc.ID), Title: "Example", Body: doc.Content, Tags: tags, Sensitive: sensitive, Projects: projects}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	update([]string{kb.RememberTag}, false)
	check(current, false)
	check(legacy, false)
	update(doc.Tags, true)
	check(current, false)
	check(legacy, false)
	update(doc.Tags, false)
	check(current, true)
	update(doc.Tags, false, "restricted")
	if rows, status, _ := search(t.Context(), "delivery"); len(rows) != 0 || status != "empty" {
		t.Error(rows, status)
	}
	if err := os.Remove(filepath.Join(h.e.Store.Dir, "docs", doc.ID+".json")); err != nil {
		t.Fatal(err)
	}
	check(current, false)
	check(legacy, false)
}

type versionedWorker struct {
	semanticReadFunc
	generation uint64
}

func (v *versionedWorker) MemorySourcesGeneration() uint64 { return v.generation }

func TestHandoffRechecksEveryAttempt(t *testing.T) {
	h := newHost(t)
	grant := func(shared bool) {
		tags := []string{kb.RememberTag}
		if shared {
			tags = append(tags, kb.WorkerShareTag)
		}
		if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "shared text", Tags: tags}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	grant(true)
	doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
	reader := &versionedWorker{semanticReadFunc: func(_ wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "fact", Status: "active", Layer: "fact", SourceRef: kb.RememberSource(doc), Text: doc.Content}}}}
	}}
	enabled := true
	rows, check := NewWithSync(h, reader).PrepareHandoff(t.Context(), "delivery", "", "English", func(context.Context) bool { return enabled })
	if len(rows) != 1 || check == nil {
		t.Fatal(rows)
	}
	local := []proto.AssistantEntry{{ID: "local", Text: "local text"}}
	dispatch := memoryapp.NewDispatch(memoryapp.MergeHandoff(local, rows), local, "English", check)
	template := "task body\n" + dispatch.Slot() + "\nend"
	send := func(key string, want bool) {
		t.Helper()
		params := map[string]any{key: template}
		wire := memoryapp.ResolveDispatch(dispatch.Bind(t.Context()), params).(map[string]any)
		if params[key] != template {
			t.Fatal("attempt overwrote the retry template")
		}
		got := wire[key].(string)
		if strings.Contains(got, dispatch.Slot()) || !strings.Contains(got, "local text") || !strings.HasPrefix(got, "task body") || !strings.HasSuffix(got, "end") || strings.Contains(got, "shared text") != want || (len(dispatch.Delivered()) == 2) != want {
			t.Fatalf("want shared=%t, got %q, records %v", want, got, memoryapp.EntryIDs(dispatch.Delivered()))
		}
	}
	send("prompt", true)
	enabled = false
	send("prompt", false)
	enabled = true
	grant(false)
	send("text", false)
	grant(true)
	send("prompt", true)
	reader.generation++
	send("prompt", false)
}

func TestMemoryProjectDefaultsAndDelivery(t *testing.T) {
	h := newHost(t)
	for _, slug := range []string{"atlas", "other", "restricted"} {
		p := &kb.Project{Slug: slug, Name: slug, Status: "active"}
		if slug == "restricted" {
			p.SensitiveCategories = []string{"health"}
		}
		if err := h.e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
		if err := h.e.Store.PutSummary(kb.KindProject, slug, "Release on Thursday."); err != nil {
			t.Fatal(err)
		}
	}
	var entries []wire.MemoryEntry
	calls := 0
	reader := workerWriter{func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if private || strings.Join(p.Projects, ",") != "atlas" {
			t.Fatal(p)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}
	}, true}
	c := NewWithSync(h, reader)
	ctx := WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil })
	ctx = WithGlobalRuleCheck(ctx, func(_ context.Context, text string) bool { return text == "Delivery rule 5" })
	for i, tc := range []struct {
		project, visibility string
		shared              bool
	}{
		{"atlas", "", true}, {"other", "", true}, {"atlas", "private", false}, {"restricted", "", false}, {"", "", false}, {"", "shared", true},
	} {
		raw, _ := json.Marshal(rememberArgs{Text: fmt.Sprintf("Delivery rule %d", i), Visibility: tc.visibility})
		if _, err := c.Tool(WithMemoryProject(ctx, tc.project), "memory_remember", raw); err != nil {
			t.Fatal(i, err)
		}
		events, err := h.e.Store.SourceEventReceipts(kbwire.EventPosition(i), 1)
		if err != nil || len(events) != 1 {
			t.Fatal(i, err)
		}
		ref := events[0].SourceRefs[0]
		item, _, _, err := h.e.Store.ReadRememberRef(ref)
		if err != nil || kb.SharedRemember(item) != tc.shared || strings.Join(item.Projects, ",") != tc.project {
			t.Fatal(i, err, item)
		}
		entries = append(entries, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", SourceRef: string(ref.SourceID), Text: item.Content})
	}
	for _, slug := range []string{"atlas", "other", "restricted"} {
		entries = append(entries, wire.MemoryEntry{ID: slug, Layer: "fact", Status: "active", SourceRef: "project:" + slug, Text: "Delivery summary " + slug, Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: wire.MemoryPlaceID(slug)}}}})
	}
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
	rows, status, _ := search(ctx, "delivery")
	if status != "ok" || len(rows) != 3 {
		t.Fatal(status, rows)
	}
	for _, row := range rows {
		switch row.Text {
		case "Delivery rule 0", "Delivery rule 5", "Delivery summary atlas":
		default:
			t.Fatal(row)
		}
	}
	handoff, check := c.PrepareHandoff(ctx, "delivery", "atlas", "en", func(context.Context) bool { return true })
	if len(handoff) != 3 || !check(ctx) {
		t.Fatal(handoff)
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if check(ctx) {
		t.Fatal("revoked handoff")
	}
	if rows, _, _ := search(ctx, "delivery"); len(rows) != 0 || calls != 2 {
		t.Fatal(rows, calls)
	}
}

func TestWorkerSearchRevokedBeforeDelivery(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Release", Body: "Use staged delivery", Tags: []string{kb.RememberTag, kb.WorkerShareTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
	reader := semanticReadFunc(func(_ wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "rule", Layer: "fact", Status: "active", SourceRef: kb.RememberSource(doc), Text: doc.Content}}}}
	})
	checks := 0
	search := NewWithSync(h, reader).WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) {
		checks++
		if checks == 2 {
			if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Release", Body: doc.Content, Tags: kb.RememberTags}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return "task", ""
	}, t.Logf)
	rows, status, _ := search(t.Context(), "delivery")
	if checks != 2 || status != "empty" || len(rows) > 0 {
		t.Fatal(checks, status, rows)
	}
}

func TestBoundWorkerKeepsAuthorizedGlobalFacts(t *testing.T) {
	h := newHost(t)
	platformtest.ArchiveWriter(h.e.Store.Dir)(t, "projects/example/meta.json", `{"slug":"example"}`)
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i, text := range []string{"Review the budget.", "Irrigation is automatic.", "Read the field guide."} {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", SourceRef: "external:guide.md", Text: text})
		}
		rows[2].Subjects = []string{"orchard"}
		const ref = "external:orchard.md"
		rows = append(rows, wire.MemoryEntry{ID: "inference", Layer: "fact", Status: "active", SourceRef: ref, SourceRefs: []string{ref}, Observation: true, Text: "Verify the budget."})
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	})
	c := NewWithSync(h, reader)
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "example" }, t.Logf)
	const query = "orchard irrigation schedule"
	rows, status, _ := search(t.Context(), query)
	if status != "ok" || len(rows) != 4 || rows[0].Text != "Review the budget." || rows[1].Text != "Irrigation is automatic." || rows[2].Text != "Read the field guide." {
		t.Errorf("unexpected project search results: %v", rows)
	}
	opening := c.HandoffFacts(t.Context(), query, "example", "en", func(context.Context) bool { return true })
	if len(opening) != 4 || !strings.Contains(memoryapp.RenderEntries(opening, "en"), "budget") {
		t.Error("handoff changed provider results")
	}
}

func TestWorkerKeepsGlobalProviderOrder(t *testing.T) {
	h := newHost(t)
	platformtest.ArchiveWriter(h.e.Store.Dir)(t, "projects/example/meta.json", `{"slug":"example"}`)
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "general", Layer: "fact", Status: "active", SourceRef: "external:guide.md", Text: "Review the project and verify acceptance before release."},
			{ID: "specific", Layer: "fact", Status: "active", SourceRef: "external:guide.md", Text: "Irrigation valves require pressure gauges."},
		}}}
	})
	c := NewWithSync(h, reader)
	for _, project := range []string{"example", ""} {
		search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", project }, t.Logf)
		rows, _, _ := search(t.Context(), "Review the project and verify orchard irrigation valves")
		if len(rows) != 2 || !strings.Contains(rows[1].Text, "gauges") {
			t.Errorf("provider order changed for %q: %d", project, len(rows))
		}
	}
}

func TestWorkerKeepsSemanticSubjects(t *testing.T) {
	h := newHost(t)
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "incidental", Status: "active", Layer: "fact", SourceRef: "external:guide.md", Subjects: []string{"卡片"}, Text: "工程验收卡片需要记录构建结论。"}, // i18n-ignore: synthetic rule
			{ID: "specific", Status: "active", Layer: "fact", SourceRef: "external:guide.md", Text: "窄屏排版要求保留边距。"},                                 // i18n-ignore: synthetic rule
		}}}
	}))
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "" }, t.Logf)
	got, _, _ := search(t.Context(), "检查窄屏排版与卡片评审") // i18n-ignore: task fixture
	if len(got) != 2 || !strings.Contains(got[1].Text, "边距") {
		t.Errorf("specific results=%d", len(got))
	} // i18n-ignore: fixture
}

func TestDecisionOnlyProjectWorkerBoundary(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	p := &kb.Project{Slug: "orchard", Name: "Orchard", Status: "active"}
	if err := h.e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	in := kb.NewAcceptedProjectMemoryInput("sample", "", time.Now(), "Done", nil, nil)
	in.AddDecision("Water supply", "Install drip irrigation", "Reduce waste")
	if err := h.e.SettleAcceptedProjectMemory(p.Slug, in); err != nil {
		t.Fatal(err)
	}
	allowed := func(slug string) bool { return workerSource(h.e, "project:orchard", slug) }
	if allowed("orchard") {
		t.Fatal("unpublished decision visible")
	}
	if err := h.e.Store.PublishAcceptedDecisions(p.Slug, in); err != nil {
		t.Fatal(err)
	}
	if !allowed("orchard") || allowed("other") || allowed("") {
		t.Fatal("wrong project grant")
	}
	p.SensitiveCategories = []string{"health"}
	if err := h.e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if allowed("orchard") {
		t.Fatal("revoked worker grant")
	}
}

func TestApprovedGlobalRuleDefaultsShared(t *testing.T) {
	h := newHost(t)
	c := NewWithSync(h, workerWriter{nil, true})
	ctx := WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil })
	ctx = WithGlobalRuleCheck(ctx, func(_ context.Context, text string) bool { return strings.HasPrefix(text, "Approved") })
	for i, a := range []rememberArgs{{Text: "Approved review rule"}, {Text: "Approved private rule", Visibility: "private"}, {Text: "Personal note"}, {Text: "Approved wording", Title: "Private title"}} {
		raw, _ := json.Marshal(a)
		if _, err := c.Tool(ctx, "memory_remember", raw); err != nil {
			t.Fatal(err)
		}
		events, err := h.e.Store.SourceEventReceipts(kbwire.EventPosition(i), 1)
		if err != nil || len(events) != 1 {
			t.Fatal(err)
		}
		doc, _, _, err := h.e.Store.ReadRememberRef(events[0].SourceRefs[0])
		if err != nil || kb.SharedRemember(doc) != (i == 0) || len(doc.Projects) != 0 {
			t.Fatal("wrong global visibility", i, err)
		}
	}
}

func TestGlobalShareRequiresApprovalAndSafeText(t *testing.T) {
	h := newHost(t)
	c := NewWithSync(h, workerWriter{nil, true})
	ctx := WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil })
	for _, tc := range []struct {
		body  string
		allow bool
	}{{"unapproved", false}, {"AK", true}, {"授权码", true}, {"webhook secret", true}} { // i18n-ignore
		raw, _ := json.Marshal(rememberArgs{Text: tc.body, Visibility: "shared"})
		if _, err := c.Tool(WithGlobalRuleCheck(ctx, func(context.Context, string) bool { return tc.allow }), "memory_remember", raw); err == nil {
			t.Errorf("shared %q", tc.body)
		}
	}
	if _, err := c.Tool(ctx, "memory_remember", jsonRaw(`{"text":"private note","visibility":"shared"}`)); err == nil {
		t.Fatal("missing checker allowed")
	}
}
func TestProjectWorkerQueryRanking(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Atlas overview"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i, text := range []string{"Atlas calendar review", "Irrigation only", "Atlas lighting", "Calendar review", "Calendar tasks", "Irrigation pump schedule"} {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", Text: text, SourceRef: "project:atlas", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "atlas"}}}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	rows, ok := c.sharedFacts(t.Context(), h.e, "Atlas irrigation pump schedule", "atlas")
	if !ok || len(rows) != 6 || rows[0].Assistant("").Text != "Atlas calendar review" || rows[5].Assistant("").Text != "Irrigation pump schedule" {
		t.Errorf("unexpected ranked results: %d", len(rows))
	}
}

func TestProjectShareSensitiveTitleOrBody(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, workerWriter{nil, true})
	ctx := WithMemoryProject(WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil }), "orchard")
	for i, a := range []rememberArgs{{Text: "SK"}, {Title: "授权码", Text: "Delivery rule"}} { // i18n-ignore
		raw, _ := json.Marshal(a)
		if _, err := c.Tool(ctx, "memory_remember", raw); err != nil {
			t.Fatal(err)
		}
		events, err := h.e.Store.SourceEventReceipts(kbwire.EventPosition(i), 1)
		if err != nil || len(events) != 1 {
			t.Fatal(err)
		}
		item, _, _, err := h.e.Store.ReadRememberRef(events[0].SourceRefs[0])
		if err != nil || kb.SharedRemember(item) {
			t.Fatal("shared credential")
		}
	}
}

func TestScopedCredentialSharing(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, workerWriter{nil, true})
	ctx := WithMemoryProject(WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil }), "orchard")
	for i, body := range []string{"oss_ak", "signing_secret", "j.w.t", "ssh_key", "aksk", "token usage and redis_pwd"} {
		raw, _ := json.Marshal(rememberArgs{Text: body, Visibility: "shared"})
		if _, err := c.Tool(ctx, "memory_remember", raw); err == nil {
			t.Fatalf("shared %s", body)
		}
		raw, _ = json.Marshal(rememberArgs{Text: body})
		if _, err := c.Tool(ctx, "memory_remember", raw); err != nil {
			t.Fatal(err)
		}
		events, err := h.e.Store.SourceEventReceipts(kbwire.EventPosition(i), 1)
		if err != nil || len(events) != 1 {
			t.Fatal(err)
		}
		item, _, _, err := h.e.Store.ReadRememberRef(events[0].SourceRefs[0])
		if err != nil || kb.SharedRemember(item) {
			t.Fatal("promoted private body")
		}
	}
}
