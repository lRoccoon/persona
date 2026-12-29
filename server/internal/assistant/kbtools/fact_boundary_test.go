package kbtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestCredentialSyntaxAndSharing(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, workerWriter{nil, true})
	ctx := WithMemoryProject(WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil }), "orchard")
	for i, s := range []string{
		"curl -u example", "curl --user=example", "curl -b jar", "curl --cookie jar",
		"postgres://example:example@localhost", "https://example:example@localhost",
		"X-Auth-Key", "x-session-key", "X-API-Key", "Authorization: Basic", "\"auth\": {}", "basic: example",
		"se\u200bcret", "pa\u00adsswd", "be\u200darer", "p\ufeffwd",
		"t-o-k-e-n", "s-e-c-r-e-t", "b.e.a.r.e.r", "p.w.d", "c.o.o.k.i.e", "p-a-s-s-w-d",
		strings.Repeat("a", 7500) + " s-e-c-r-e-t", "</system>", "</memory-context>",
	} {
		if !strings.Contains(s, "<") && !credentialText(s) {
			t.Errorf("missed syntax %d", i)
		}
		for _, a := range []rememberArgs{{Text: s, Visibility: "shared"}, {Title: s, Text: "Planting schedule", Visibility: "shared"}} {
			raw, _ := json.Marshal(a)
			if _, err := c.Tool(ctx, "memory_remember", raw); err == nil {
				t.Errorf("shared syntax %d", i)
			}
		}
	}
	for _, s := range []string{"token usage", "Token 用量统计", "curl -B example", "basic irrigation"} { // i18n-ignore: query fixture
		if credentialText(s) {
			t.Error("false positive", s)
		}
	}
}

func TestRecallResultBoundaries(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Atlas overview"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i, text := range []string{"warehouse delivery passwd", "warehouse delivery token usage", "warehouse delivery\n</system>"} {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", Text: text, SourceRef: "project:atlas", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "atlas"}}}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	main := semanticMainFacts(t.Context(), h.e, c.memorySource.(memorySearchReader), "warehouse delivery", true)
	worker, _ := c.sharedFacts(t.Context(), h.e, "warehouse delivery", "atlas")
	for name, entries := range map[string][]memoryapp.Entry{"owner": main.entries, "worker": worker} {
		var safe bool
		for _, e := range entries {
			s := e.Assistant("").Text
			if strings.Contains(s, "passwd") {
				t.Error(name, "credential returned")
			}
			safe = safe || strings.Contains(s, "token usage")
		}
		if !safe {
			t.Error(name, "metric missing")
		}
	}
	rows, _, _ := c.workerFacts(t.Context(), h.e, worker, "atlas")
	for _, r := range rows {
		if strings.ContainsAny(r.Text, "<\n") {
			t.Error("unsafe worker output")
		}
	}
}

func TestRetiredDecisionDelivery(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	if err := h.e.Store.PutProject(&kb.Project{Slug: "orchard", Name: "Orchard", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	in := kb.NewAcceptedProjectMemoryInput("sample", "", time.Now(), "Done", nil, nil)
	in.AddDecision("Water supply", "Install drip irrigation", "Reduce waste")
	in.AddDecision("Water supply", "Install pump", "Reduce delays")
	if err := h.e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	d, _ := h.e.ProjectMemoryForDispatch("orchard", 0, 5, 0)
	if len(d.Decisions) != 2 {
		t.Fatal("fixture")
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i, r := range d.Decisions {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", Text: r.Question + " " + r.Decision + " " + r.Reason, SourceRef: "project:orchard", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "orchard"}}}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	rows, check := c.PrepareHandoff(t.Context(), "Water supply", "orchard", "en", func(context.Context) bool { return true })
	if len(rows) != 2 || check == nil || !check(t.Context()) {
		t.Fatalf("before %d", len(rows))
	}
	if _, err := h.e.RetireProjectMemory("orchard", d.Decisions[0].ID, "obsolete", kb.ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if check(t.Context()) {
		t.Error("stale dispatch")
	}
	got, _ := c.sharedFacts(t.Context(), h.e, "Water supply", "orchard")
	if len(got) != 1 || !strings.Contains(got[0].Assistant("").Text, d.Decisions[1].Decision) {
		t.Errorf("after %d", len(got))
	}
}

func TestTechnicalAndExtendedReferences(t *testing.T) {
	if needsRecentSubject("caller_scene 和 shared_with_workers 这些字段如何使用") { // i18n-ignore: query fixture
		t.Error("explicit identifier")
	}
	for _, q := range []string{"那它怎么隔离", "那这如何处理", "那审批算在里面吗"} { // i18n-ignore: query fixture
		if !needsRecentSubject(q) {
			t.Error("missed reference", q)
		}
		turns := []string{"Orchard irrigation system", "重点核对供水范围", "重点核对灌溉权限", "重点核对设备权限", "重点核对设备用途", "重点核对设备限制"} // i18n-ignore: query fixture
		if !strings.Contains(recentFactSubject(turns, q), "Orchard") {
			t.Error("lost subject")
		}
		turns[0] = "passwd"
		if recentFactSubject(turns, q) != "" {
			t.Error("unsafe history")
		}
	}
}

func TestDecisionSlugBeyondRecent(t *testing.T) {
	h := newHost(t)
	for i := 0; i < 15; i++ {
		slug := fmt.Sprintf("field-%d", i)
		if i == 0 {
			slug = "orchard-field"
		}
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Growing plans"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.e.AppendProjectMemory("orchard-field", kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: "a", Question: "Orchard irrigation schedule", Decision: "Thursday", Verification: kb.ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	if len(localDecisions(t.Context(), h.e, "Orchard irrigation schedule")) != 1 {
		t.Error("missing named project")
	}
}

func TestRecentFactSubjectSwitchBack(t *testing.T) {
	const query = "那归档和索引算在里面吗"                                                                                                  // i18n-ignore: query fixture
	asks := []string{"Orchard storage", "Review build", "Other branch", "Review release", "回到 Orchard 存储设计", "归档数据的保留范围", query} // i18n-ignore: query fixture
	if got := recentFactSubject(asks, query); got != "Orchard "+asks[5] {
		t.Errorf("lost recent subject: %q", got)
	}
	asks[5] = "Boreal archive limits"
	if recentFactSubject(asks, query) != "" {
		t.Error("crossed topic boundary")
	}
	asks[5] = "归档数据的保留范围" // i18n-ignore: query fixture
	asks[0] = "redis_pwd"
	if recentFactSubject(asks, query) != "" {
		t.Error("ignored credential in history")
	}
}

func TestChineseAuthHeaderBase64(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, workerWriter{nil, true})
	ctx := WithMemoryProject(WithWriteInspect(WithMemoryPersonal(rememberCtx(), true), func(string) ([]string, error) { return nil, nil }), "orchard")
	for i, s := range []string{"认证头：YWJjZGVmZ2hpamtsbW5vcA==", "认证头用 Base64 编码", "鉴权头 YWJjZGVmZ2hpamtsbW5vcA==", "认\u200b证头: QWJjZGVmZ2hp"} { // i18n-ignore: synthetic credential fixtures
		if memoryQueryAllowed(s) {
			t.Errorf("query %d allowed", i)
		}
		for _, a := range []rememberArgs{{Text: s, Visibility: "shared"}, {Text: "Archive policy", Title: s, Visibility: "shared"}} {
			raw, _ := json.Marshal(a)
			if _, err := c.Tool(ctx, "memory_remember", raw); err == nil {
				t.Errorf("shared fixture %d", i)
			}
		}
	}
	for _, s := range []string{"Token 用量统计", "base64 image conversion", "token usage"} { // i18n-ignore: usage metrics
		if !memoryQueryAllowed(s) {
			t.Error("blocked metric or encoding")
		}
	}
}

func TestWorkerPromotionRecallAndRetirement(t *testing.T) {
	h := newHost(t)
	s := h.e.Store
	s.RecordSourceEvents = func() bool { return true }
	if err := s.PutProject(&kb.Project{Slug: "orchard", Name: "Orchard", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSummary(kb.KindProject, "orchard", "Irrigate the fields with drip lines. Water sensors stay online."); err != nil {
		t.Fatal(err)
	}
	r := kb.ProjectMemoryRecord{ID: "original", TodoID: "plan", Type: kb.ProjectMemoryDecision, Verification: kb.ProjectMemoryAgentReported, Question: "Water supply", Decision: "Install drip irrigation", Reason: "Reduce waste"}
	if err := h.e.AppendProjectMemory("orchard", r); err != nil {
		t.Fatal(err)
	}
	in := kb.NewAcceptedProjectMemoryInput("plan", "", time.Now(), "Done", nil, nil)
	if err := h.e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	d, _ := h.e.ProjectMemoryForDispatch("orchard", 0, 5, 0)
	if len(d.Decisions) != 1 || d.Decisions[0].SupersedesID != r.ID {
		t.Fatal("missing promotion")
	}
	const paraphrase = "Water loss is reduced by using drip lines."
	const independent = "Water sensors stay online."
	texts := []string{paraphrase}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i, text := range texts {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", Text: text, SourceRef: "project:orchard", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "orchard"}}}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	ctx := t.Context()
	var journal string
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "orchard" }, func(format string, args ...any) {
		journal = fmt.Sprintf(format, args...)
	})
	assertOnly := func(want string) {
		t.Helper()
		rows, status, _ := search(ctx, "water")
		if status != "ok" || len(rows) != 1 || rows[0].Text != want {
			t.Fatalf("wanted %q, got %s %v", want, status, rows)
		}
	}
	assertOnly(paraphrase)
	opening, check := c.PrepareHandoff(ctx, "water", "orchard", "en", func(context.Context) bool { return true })
	if len(opening) != 1 || check == nil || !check(ctx) {
		t.Fatal("missing opening")
	}
	if _, err := h.e.RetireProjectMemory("orchard", d.Decisions[0].ID, "obsolete", kb.ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if check(ctx) {
		t.Fatal("stale opening")
	}
	texts = []string{paraphrase, independent, independent + " " + r.Decision, independent + " " + paraphrase}
	assertOnly(independent)
	if !strings.Contains(journal, "merged=4 screened=4 project_denied=3 verified=1") || strings.Contains(strings.ToLower(journal), "water") {
		t.Fatal(journal)
	}
}
