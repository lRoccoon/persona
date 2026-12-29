// Package kbtoolstest supplies memory providers for tool and dispatch tests.
//
//persona:layer testkit
package kbtoolstest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/proto"
)

// AssertMemoryOffTools checks discovery against the original localized search contract.
func AssertMemoryOffTools(t testing.TB, assistant, worker []proto.Tool, search proto.Tool) {
	t.Helper()
	if slices.ContainsFunc(assistant, func(tool proto.Tool) bool { return tool.Name == "memory_remember" }) {
		t.Fatal("disabled writer listed")
	}
	i := slices.IndexFunc(worker, func(tool proto.Tool) bool { return tool.Name == search.Name })
	if i < 0 {
		t.Fatalf("missing worker tool %s", search.Name)
	}
	got := worker[i]
	if got.Description != search.Description || !bytes.Equal(got.InputSchema, search.InputSchema) || bytes.Contains(got.InputSchema, []byte(`"memory"`)) {
		t.Fatal("default worker search changed")
	}
}

type WorkerReader struct {
	Read atomic.Bool
	platformtest.GuestExt
	entries []wire.MemoryEntry
}

func (*WorkerReader) PrimaryMemoryConfigured() bool { return true }
func (*WorkerReader) WorkerMemoryWritable() bool    { return true }
func (r *WorkerReader) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, private bool) []extmgr.MemorySourceRead {
	r.Read.Store(true)
	if private {
		panic("worker asked for private data")
	}
	return []extmgr.MemorySourceRead{{Extension: "sample", Contribution: "memory", Dataset: "test", SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: r.entries}}}}
}

// Load deliberately returns both private and shared entries to test the host boundary.
func (reader *WorkerReader) Load(t *testing.T, ctx context.Context, k *knowledge.Component, write func(context.Context, string, json.RawMessage) (string, error)) {
	t.Helper()
	owner := kbtools.WithMemoryPersonal(kbrel.WithCaller(ctx, kbrel.Caller{Known: true}), true)
	owner = kbtools.WithWriteInspect(owner, func(string) ([]string, error) { return nil, nil })
	owner = kbtools.WithGlobalRuleCheck(owner, func(_ context.Context, text string) bool { return text == "Shared synthesis" })
	for _, args := range []string{`{"text":"Private synthesis"}`, `{"text":"Shared synthesis","visibility":"shared_with_workers"}`} {
		if _, err := write(owner, "memory_remember", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
	}
	e, err := k.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events, err := e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 2 {
		t.Fatal(err, len(events))
	}
	for _, event := range events {
		ref := event.SourceRefs[0]
		_, raw, _, err := e.Store.ReadRememberRef(ref)
		if err != nil {
			t.Fatal(err)
		}
		reader.entries = append(reader.entries, wire.MemoryEntry{ID: string(ref.DocID), Text: string(raw), SourceRef: string(ref.SourceID), Status: "active", Layer: "fact"})
	}

}

// CheckPublishedNotes exercises linked and unlinked workers with background search enabled.
func CheckPublishedNotes(t *testing.T, archive string, agentKnowledgeToolNames []string, enable func(), names func(string, string) []string, call func(*testing.T, string, string, string, map[string]string) proto.ToolResult) {
	write := platformtest.ArchiveWriter(archive)
	const query = "synthesis"
	const project = "projects/other-project/agent-notes.md"
	const topic = "topics/release-practices/agent-notes.md"
	find := func(t *testing.T, args map[string]string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentSearch, args)
	}
	read := func(t *testing.T, path string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentRead, map[string]string{"path": path})
	}

	write(t, project, "# Project synthesis\n- Timeline: shipped a bounded rollout.")
	write(t, topic, "# Topic synthesis\n- Use a dry run before a rollout.")
	platformtest.AssertToolText(t, find(t, map[string]string{"query": "SYNTHESIS"}), `{"paths":["`+project+`","`+topic+`"],"truncated":false}`)
	platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "scope": "topics"}), `{"paths":["`+topic+`"],"truncated":false}`)
	platformtest.AssertToolText(t, read(t, project), "# Project synthesis\n- Timeline: shipped a bounded rollout.")
	platformtest.AssertToolText(t, read(t, topic), "# Topic synthesis\n- Use a dry run before a rollout.")

	for _, caller := range [][2]string{{"mac", ""}, {"mac", "unlinked"}, {"mac", "worker-guest"}} {
		machine, session := caller[0], caller[1]
		for _, tool := range names(machine, session) {
			if slices.Contains(agentKnowledgeToolNames, tool) {
				t.Errorf("%v discovered %s", caller, tool)
			}
		}
		if !call(t, machine, session, assistantwire.KBAgentRead, map[string]string{"path": project}).IsError ||
			!call(t, machine, session, assistantwire.KBAgentSearch, map[string]string{"query": query}).IsError {
			t.Errorf("%v used a private knowledge tool", caller)
		}
	}
	enable()
	if !call(t, "mac", "unlinked", assistantwire.KBAgentSearch, map[string]string{"query": query}).IsError {
		t.Fatal("background search accepted an unlinked agent")
	}
	// A computer carrying legacy work metadata gets the same agent knowledge tools as a personal computer.
	for _, name := range agentKnowledgeToolNames {
		if !slices.Contains(names("work", "worker"), name) {
			t.Errorf("legacy work computer did not discover %s", name)
		}
	}
	platformtest.AssertToolText(t, call(t, "work", "worker", assistantwire.KBAgentRead, map[string]string{"path": project}), "# Project synthesis\n- Timeline: shipped a bounded rollout.")
	platformtest.AssertToolText(t, call(t, "work", "worker", assistantwire.KBAgentSearch, map[string]string{"query": query, "scope": "topics"}), `{"paths":["`+topic+`"],"truncated":false}`)
}

type WorkerAccess struct {
	Origin, Space, Project        string
	Visitor, Guest, Closed, Allow bool
}

func CheckWorkerAccess(t *testing.T, run func(WorkerAccess) (string, string)) {
	t.Helper()
	for _, tc := range []WorkerAccess{
		{}, {Origin: "inbox"}, {Origin: "meeting"}, {Origin: "lark_agent"}, {Origin: "extension"},
		{Origin: "user", Visitor: true}, {Origin: "user", Guest: true}, {Origin: "user", Space: "other"},
		{Origin: "user", Project: "example", Allow: true}, {Origin: "user", Allow: true}, {Origin: "user", Closed: true},
	} {
		opening, got := run(tc)
		if tc.Allow && (!strings.Contains(opening, "Shared synthesis") || strings.Contains(opening, "Private synthesis")) {
			t.Fatal("unexpected opening", opening)
		}
		if strings.Contains(got, "memory_status") != tc.Allow || strings.Contains(got, "Shared synthesis") != tc.Allow || strings.Contains(got, "Private synthesis") {
			t.Fatalf("source %+v: %s", tc, got)
		}
	}
}

type OpeningCase struct {
	Bound, Change, TaskProject                    string
	Source, Kind, Space, Project, Inbox, Explicit string
	Visitor, Outward, Revoke, Allow               bool
}

func (tc OpeningCase) AfterPreparation() (string, string) {
	if tc.Revoke {
		return "main", tc.Project
	}
	if tc.Change == "project" {
		return tc.Source, tc.Bound
	}
	return tc.Source, tc.Project
}

func (r *WorkerReader) CheckBoundOpenings(t *testing.T, archive string, k *knowledge.Component, prepare func(OpeningCase) *memoryapp.Dispatch) {
	t.Helper()
	platformtest.ArchiveWriter(archive)(t, "projects/restricted/meta.json", `{"slug":"restricted","sensitive_categories":["health"]}`)
	e, err := k.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const fact = "Project synthesis"
	if err := e.Store.PutSummary(kb.KindProject, "example", fact); err != nil {
		t.Fatal(err)
	}
	before := r.entries
	defer func() { r.entries = before }()
	r.entries = append(r.entries, wire.MemoryEntry{ID: "example", Layer: "fact", Status: "active", SourceRef: "project:example", Text: fact,
		Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "example"}}}})
	for _, tc := range []OpeningCase{
		{Kind: "user", Bound: "example", Allow: true},
		{Kind: "user", Bound: "example", Revoke: true},
		{Kind: "user", Bound: "example", Change: "project"},
		{Kind: "user", Bound: "example", Change: "direction"},
		{Kind: "user", Bound: "restricted"},
		{Kind: "user", Bound: "restricted", Explicit: "assistant-session"},
		{Kind: "user", Bound: "example", Project: "example", TaskProject: "other"},
		{Kind: "user", Bound: "example", Visitor: true},
		{Kind: "user", Bound: "example", Outward: true},
		{Kind: "inbox", Bound: "example"},
		{Kind: "user", Bound: "example", Inbox: "item"},
		{Source: "scoped", Kind: "user", Bound: "example", Space: "health"},
		{Source: "ordinary", Kind: "user", Bound: "example"},
		{Source: "main", Kind: "user", Allow: true},
		{Source: "worker-guest", Kind: "user"}, {Kind: "user", Visitor: true}, {Kind: "meeting"}, {Kind: "inbox"}, {Kind: "user", Inbox: "item"},
		{Kind: "user", Outward: true}, {Source: "scoped", Kind: "user", Space: "health"}, {Kind: "user", Project: "restricted"},
		{}, {Source: "ordinary", Kind: "user"}, {Kind: "user", Explicit: "assistant-session", Allow: true}, {Kind: "user", Explicit: "main"}, {Kind: "user", Revoke: true}, {Kind: "user", Allow: true},
	} {
		if tc.Source == "" {
			tc.Source = "assistant-session"
		}
		if tc.Project == "" && tc.Bound == "" {
			tc.Project = "example"
		}
		if tc.TaskProject == "" {
			tc.TaskProject = tc.Project
		}
		r.Read.Store(false)
		d := prepare(tc)
		wire := memoryapp.ResolveDispatch(d.Bind(t.Context()), map[string]any{"prompt": d.Slot()}).(map[string]any)
		text := wire["prompt"].(string)
		if r.Read.Load() != (tc.Allow || tc.Revoke || tc.Change != "") || strings.Contains(text, fact) != tc.Allow || strings.Contains(text, "Private synthesis") || (len(d.Delivered()) > 0) != tc.Allow {
			t.Errorf("opening %+v read=%t delivered=%d project=%t", tc, r.Read.Load(), len(d.Delivered()), strings.Contains(text, fact))
		}
	}
}

type SceneReader struct {
	Configured bool
	Budget     time.Duration
	Asked      []wire.MemoryEntriesParams
	Scene      []extmgr.MemorySourceRead
}

func (*SceneReader) MemorySourcesGeneration() uint64 { return 1 }
func (*SceneReader) MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	return nil
}
func (r *SceneReader) MemorySceneConfigured() bool { return r.Configured }
func (r *SceneReader) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	r.Asked = append(r.Asked, p)
	deadline, _ := ctx.Deadline()
	r.Budget = time.Until(deadline)
	return r.Scene
}

type PoolReader struct {
	Mu     sync.Mutex
	Gen    uint64
	Reads  int
	Out    []extmgr.MemorySourceRead
	OnRead func(n int)
}

func (f *PoolReader) MemorySourceReads(_ context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	f.Mu.Lock()
	f.Reads++
	n, out, onRead := f.Reads, f.Out, f.OnRead
	f.Mu.Unlock()
	if onRead != nil {
		onRead(n)
	}
	if b.PageLimit != 200 || b.MaxPages != 250 || b.ReadTimeout != 2*time.Minute || b.TotalMost != 128<<20 ||
		b.CallTimeout != 10*time.Second || b.AnswerMost != 1<<20 {
		return []extmgr.MemorySourceRead{{Err: errors.New("unexpected bounds")}}
	}
	return out
}

func (f *PoolReader) MemorySourcesGeneration() uint64 {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Gen
}

// ReadsNow waits for the background cache refresh before checking the count.
func (f *PoolReader) ReadsNow(t *testing.T, c interface{ Wait(context.Context) error }) int {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Wait(waitCtx); err != nil {
		t.Fatal("the background read did not finish in 5s")
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Reads
}

// TurnReader counts only targeted engine calls. A legacy cache refresh
// remains available even with no primary selected.
type TurnReader struct {
	platformtest.GuestExt
	SceneReader
	Block   bool
	Primary int
	// PrimaryParams records every primary read's params.
	PrimaryParams []wire.MemoryEntriesParams
	// Local reports a loopback-only primary engine via LocalPrimaryMemory.
	Local bool
	// Entries are returned by the primary read as one tagged page.
	Entries []wire.MemoryEntry
}

func (r *TurnReader) PrimaryMemoryConfigured() bool { return r.Configured }
func (r *TurnReader) LocalPrimaryMemory() bool      { return r.Local }
func (r *TurnReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	r.Primary++
	r.PrimaryParams = append(r.PrimaryParams, p)
	if r.Block {
		<-ctx.Done()
	}
	if len(r.Entries) == 0 {
		return nil
	}
	return []extmgr.MemorySourceRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: r.Entries}}}}
}

func (r *TurnReader) MemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	rows := r.SceneReader.MemorySceneReads(ctx, b, p)
	if r.Block {
		<-ctx.Done()
	}
	return rows
}

func AssertTurnDeadline(t *testing.T, r *TurnReader, run func() string) {
	t.Helper()
	r.Configured, r.Block = true, true
	start := time.Now()
	got := run()
	if elapsed := time.Since(start); got != "fixed snapshot" || elapsed < memoryapp.MainReadTimeout-200*time.Millisecond || elapsed > memoryapp.MainReadTimeout+600*time.Millisecond || len(r.Asked) != 1 || r.Primary != 0 {
		t.Fatalf("snapshot=%q elapsed=%s scene=%d primary=%d", got, elapsed, len(r.Asked), r.Primary)
	}
}

// LedgerPage simulates the manager's scope and pagination for dispatch tests.
func LedgerPage(entries []proto.AssistantEntry, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	var match []proto.AssistantEntry
	for _, e := range entries {
		if e.Scope.Personal && !personal {
			continue
		}
		if f := p.Scope; f != nil {
			if f.Executor != "" && e.Scope.Executor != "any" && e.Scope.Executor != f.Executor {
				continue
			}
			if len(f.Machine) > 0 && len(e.Scope.Machine) > 0 && !slices.ContainsFunc(f.Machine, func(m string) bool { return slices.Contains(e.Scope.Machine, m) }) {
				continue
			}
		}
		match = append(match, e)
	}
	slices.Reverse(match)
	from, _ := strconv.Atoi(p.After)
	limit := p.Limit
	if limit == 0 {
		limit = 50
	}
	out := proto.AssistantEntriesResult{Entries: []proto.AssistantEntry{}}
	if from < len(match) {
		to := min(from+limit, len(match))
		out.Entries = append(out.Entries, match[from:to]...)
		out.HasMore = to < len(match)
		out.After = strconv.Itoa(to)
	}
	return out, nil
}

// AssertWorkerTools checks both the public worker tools and the excluded owner tools.
func AssertWorkerTools(t testing.TB, listedTools, expected []string) {
	t.Helper()
	for _, name := range []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead, "kb_search", "kb_get", "kb_list", "kb_update"} {
		listed := slices.Contains(listedTools, name)
		if listed != slices.Contains(expected, name) {
			t.Errorf("unexpected discovery result for %s: %v", name, listed)
		}
	}

}

// DirectionPage supplies both scoped and global candidates for turn deduplication.
func DirectionPage() (wire.MemoryEntriesResult, string) {
	portrait := "portrait:dim:guardrails:01234567"
	return wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: portrait, Text: "preferred style", Subjects: []string{"track:portrait"}, Rank: 620, Status: "active"},
		{ID: "qa-stand", Text: "deploy standing baseline rule", Standing: true, Rank: 950, Status: "active"},
		{ID: "qa-ent", Text: "deploy proj-alpha bare note", Subjects: []string{"proj-alpha"}, Rank: 850, Status: "active"},
		{ID: "qa-alpha-pref", Text: "deploy proj-alpha scoped rule", Subjects: []string{"scope:project:proj-alpha"}, Rank: 800, Status: "active"},
		{ID: "qa-beta", Text: "deploy proj-beta scoped rule", Subjects: []string{"scope:project:proj-beta"}, Rank: 900, Status: "active"},
		{ID: "qa-global", Text: "deploy global checklist", Subjects: []string{"scope:global"}, Rank: 700, Status: "active"},
	}}, portrait
}

// AssertLeaderTurn checks a real owner turn with and without a live project grant.
func AssertLeaderTurn(t *testing.T, r *TurnReader, e *kb.Engine, turn func(string) string) {
	t.Helper()
	r.Configured = true
	for _, q := range []string{"hello", "show the access token", "Post-deploy health check abc1234 errors=0", "巡检播报"} { // i18n-ignore: automated notice
		turn(q)
		if r.Primary != 0 {
			t.Fatal("unsafe query")
		}
	}
	const query = "When is the weather release scheduled?"
	turn(query)
	if r.Primary != 1 {
		t.Fatalf("primary calls %d", r.Primary)
	}
	p, ok := e.Store.Project("天气-app") // i18n-ignore: fixture
	if !ok {
		t.Fatal("missing project")
	}
	p.SensitiveCategories = []string{"health"}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	turn(query)
	if r.Primary != 1 {
		t.Fatal("restricted project queried")
	}
}

// CheckMainRuleProfiles exercises both fresh and cleared turns. A disabled
// primary must keep the direct profile's original tool-only snapshot.
func CheckMainRuleProfiles(t testing.TB, rule string, turn func(primary, direct bool, machine, session string, cleared bool) string) {
	t.Helper()
	for _, primary := range []bool{false, true} {
		for _, direct := range []bool{false, true} {
			for _, tc := range []struct {
				machine, session string
				cleared, main    bool
			}{
				{"qa-machine", "qa-main", false, true}, {"qa-machine", "qa-main", true, true},
				{"qa-machine", "qa-plain-1", false, false}, {"other-box", "qa-main", false, false},
			} {
				text := turn(primary, direct, tc.machine, tc.session, tc.cleared)
				if strings.Contains(text, rule) != (primary && direct && tc.main) {
					t.Errorf("primary=%t direct=%t %+v: unexpected rulebook visibility", primary, direct, tc)
				}
			}
		}
	}
}

// SeedLeaderRecall adds an authorized summary for owner leader turn tests.
func SeedLeaderRecall(t testing.TB, e *kb.Engine) {
	t.Helper()
	if _, err := e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
}

// AssertProjectRecall checks scope filtering, ranking and budget packing.
func AssertProjectRecall(t *testing.T, install func(wire.MemoryEntriesResult), idsOf func(string, string) []string) {
	t.Helper()
	page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-beta", Text: "qa: deploy alpha checklist from beta", Subjects: []string{"deploy", "scope:project:beta"}, Rank: 950, Status: "active"},
		{ID: "qa-alpha-prefix", Text: "qa: deploy checklist for alpha-v2", Subjects: []string{"scope:project:alpha-v2"}, Rank: 940, Status: "active"},
		{ID: "qa-global-high", Text: "qa: deploy global high rule", Subjects: []string{"scope:global"}, Rank: 950, Status: "active"},
		{ID: "qa-alpha-boost", Text: "qa: deploy pipeline for alpha", Subjects: []string{"SCOPE:PROJECT: Alpha "}, Rank: 800, Status: "active"},
		{ID: "qa-alpha-below", Text: "qa: deploy note below global threshold", Subjects: []string{"scope:project:alpha", "scope:project:ALPHA"}, Rank: 740, Status: "active"},
		{ID: "qa-multi-tag", Text: "qa: deploy shared alpha and beta runbook", Subjects: []string{"scope:project:beta", "scope:project:alpha"}, Rank: 780, Status: "active"},
		{ID: "qa-empty-scope", Text: "qa: deploy entry with empty project tag", Subjects: []string{"scope:project:", "scope:global"}, Rank: 720, Status: "active"},
		{ID: "qa-global-low", Text: "qa: deploy global low rule", Rank: 700, Status: "active"},
	}}
	install(page)

	// 1. Empty and whitespace-only project keep identical baseline behavior (beta stays and ranks by score/rank).
	baseNoTag := idsOf("", "")
	if got := idsOf("", "  \t "); !slices.Equal(got, baseNoTag) {
		t.Fatalf("whitespace project changed no-tag recall: %v vs %v", got, baseNoTag)
	}
	if !slices.Contains(baseNoTag, "qa-beta") || !slices.Contains(baseNoTag, "qa-alpha-boost") {
		t.Fatalf("empty project dropped entries: %v", baseNoTag)
	}
	baseWithTag := idsOf("deploy", "")
	if got := idsOf("deploy", "   "); !slices.Equal(got, baseWithTag) {
		t.Fatalf("whitespace project changed tagged recall: %v vs %v", got, baseWithTag)
	}
	if len(baseWithTag) == 0 || baseWithTag[0] != "qa-beta" {
		t.Fatalf("baseline top deploy match = %v, want qa-beta first", baseWithTag)
	}

	// 2. Non-empty project ("  AlPhA ") excludes beta/alpha-v2, boosts alpha by +200 once, preserves global/empty-scope and multi-tag matches.
	wantTagged := []string{"qa-alpha-boost", "qa-multi-tag", "qa-global-high", "qa-alpha-below", "qa-empty-scope", "qa-global-low"}
	if got := idsOf("deploy", "  AlPhA "); !slices.Equal(got, wantTagged) {
		t.Fatalf("tagged project recall = %v, want %v", got, wantTagged)
	}
	// 3. Empty tag with non-empty project still filters out other projects and applies the +200 boost.
	if got := idsOf("", "alpha"); !slices.Equal(got, wantTagged) {
		t.Fatalf("no-tag project recall = %v, want %v", got, wantTagged)
	}
	// 3b. Opt-in PERSONA_MEMRECALL_SNR=1 routes through memrecall.SelectRecall (MatchTier 3 project match beats higher-rank Tier 1 global).
	t.Run("snr_switch_on", func(t *testing.T) {
		t.Setenv("PERSONA_MEMRECALL_SNR", "1")
		if got, want := idsOf("deploy", "alpha"), []string{"qa-alpha-boost", "qa-multi-tag", "qa-alpha-below", "qa-global-high", "qa-empty-scope", "qa-global-low"}; !slices.Equal(got, want) {
			t.Fatalf("SNR tagged project recall = %v, want %v", got, want)
		}
	})
	// 4. Multi-term fullMatch/matchedTerms still take precedence over +200 score boost, while +200 breaks ties and wins budget within memoryRecallMax when term matches are equal.
	pageMulti := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-global-full", Text: "qa: deploy rollback global checklist", Subjects: []string{"scope:global"}, Rank: 500, Status: "active"},
		{ID: "qa-alpha-partial", Text: "qa: deploy alpha pipeline", Subjects: []string{"scope:project:alpha"}, Rank: 800, Status: "active"},
		{ID: "qa-beta-full", Text: "qa: deploy rollback beta checklist", Subjects: []string{"scope:project:beta"}, Rank: 999, Status: "active"},
	}}
	install(pageMulti)
	if got, want := idsOf("deploy rollback", "alpha"), []string{"qa-global-full", "qa-alpha-partial"}; !slices.Equal(got, want) {
		t.Fatalf("multi-term project recall = %v, want %v", got, want)
	}
	// Budget packing: boosted project entry (Rank 800 -> score 1010) claims memoryRecallMax ahead of higher-rank global entry (Rank 950 -> score 960).
	filler := strings.Repeat("a", 2000)
	pageBudget := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-global-big", Text: "qa: deploy global " + filler, Subjects: []string{"scope:global"}, Rank: 950, Status: "active"},
		{ID: "qa-alpha-big", Text: "qa: deploy alpha " + filler, Subjects: []string{"scope:project:alpha"}, Rank: 800, Status: "active"},
	}}
	install(pageBudget)
	if got, want := idsOf("deploy", "alpha"), []string{"qa-alpha-big"}; !slices.Equal(got, want) {
		t.Fatalf("budget project recall = %v, want %v", got, want)
	}
}
