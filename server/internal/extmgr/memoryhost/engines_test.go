package memoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/negotiation"
	"github.com/nwverse/persona/server/internal/extwire"
)

func assertMemoryText(t *testing.T, reads []MemorySourceRead, text string) {
	t.Helper()
	if len(reads) != 1 || reads[0].Err != nil || len(reads[0].Pages) != 1 ||
		len(reads[0].Pages[0].Entries) != 1 || reads[0].Pages[0].Entries[0].Text != text {
		t.Fatalf("want %q, got %+v", text, reads)
	}
}

type memoryEngineCaller func(context.Context, string, any, any) error

func (f memoryEngineCaller) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

func fixtureMemoryAnswer(out any, text string) error {
	raw, err := json.Marshal(wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{{ID: "same-id", Text: text, Status: "active"}}})
	*out.(*json.RawMessage) = raw
	return err
}

func waitMemorySignal(t *testing.T, c <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestPrimaryMemorySearchBudgetFollowsProviderRank(t *testing.T) {
	read := MemorySourceRead{Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "old-rule", Rank: 900, Standing: true, Status: "active", Text: "old rule"},
		{ID: "decision", Rank: 1000, Status: "active", Text: "decision"},
	}}}}
	used := trimMemoryEngineRead(&read, "", len("decision"), false)
	if used != len("decision") {
		t.Fatalf("read consumed %d bytes", used)
	}
	assertMemoryText(t, []MemorySourceRead{read}, "decision")
}

func TestMemoryPoolRejectsOutOfOrderCacheWrites(t *testing.T) {
	h := testService(t)

	m := h.sources.tracker
	m.generationOf = func(Runtime) uint64 { return 1 }
	var calls atomic.Int32
	first, release := make(chan struct{}), make(chan struct{})
	m.openCaller = func(string) Caller {
		return memoryEngineCaller(func(ctx context.Context, _ string, _, out any) error {
			if calls.Add(1) == 1 {
				close(first)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				return fixtureMemoryAnswer(out, "older")
			}
			return fixtureMemoryAnswer(out, "newer")
		})
	}
	bounds := memoryTestBounds()
	bounds.CallTimeout = 3 * time.Second
	done := make(chan []MemorySourceRead, 1)
	go func() { done <- h.MemorySourceReads(t.Context(), bounds) }()
	waitMemorySignal(t, first, "first pool call")
	assertMemoryText(t, h.MemorySourceReads(t.Context(), bounds), "newer")
	close(release)
	assertMemoryText(t, <-done, "older")
	m.mu.Lock()
	m.targetedPending = true
	m.mu.Unlock()
	assertMemoryText(t, h.MemorySourceReads(t.Context(), bounds), "newer")
	if calls.Load() != 2 {
		t.Fatalf("pool reuse unexpectedly made another request: %d", calls.Load())
	}
}

func TestRetiredMemoryReadCannotReplaceCurrentLease(t *testing.T) {
	var tracker Tracker
	hp := &testRuntime{}
	key := memorySourceKey{"example", "memory"}
	current, err := tracker.beginRead(key, hp, 2, 1, nil, false, false, MemoryTimeoutScopeUnspecified, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.beginRead(key, hp, 1, 1, nil, false, false, MemoryTimeoutScopeUnspecified, func() bool { return false }); !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("retired process acquired a lease: %v", err)
	}
	if current.ctx.Err() != nil {
		t.Fatal("retired process canceled the current lease")
	}
}

func TestMemoryEngineRejectsUnexpectedDataset(t *testing.T) {
	capabilities := negotiation.Set{{Name: negotiation.MemoryEntriesContract, Methods: []negotiation.Method{{
		Name: extwire.MethodMemoryEntries, Contribution: "memory", Version: ContractVersion,
	}}}}
	calls := 0
	caller := memoryEngineCaller(func(_ context.Context, _ string, _ any, out any) error {
		calls++
		*out.(*json.RawMessage) = json.RawMessage(`{"contract_version":2,"dataset_id":"foreign","entries":[],"has_more":false,"tagged":true}`)
		return nil
	})
	binding := Binding{Contribution: "memory", Dataset: "allowed"}
	var read MemorySourceRead
	readMemoryEngine(t.Context(), caller, capabilities, memoryTestBounds(), binding, memorySceneRead{}, &read)
	if read.Err == nil || len(read.Pages) != 0 || calls != 1 {
		t.Fatalf("wrong dataset admitted or downgraded: %+v, calls=%d", read, calls)
	}
}

func TestMemoryAudienceAndTopic(t *testing.T) {
	for _, tc := range []struct {
		space, project, scope string
		private               bool
	}{
		{"", "", "owner", true}, {"", "atlas", "worker", false}, {"team", "atlas", "space:team", false}, {"guest-abc", "", "guest:abc", false},
	} {
		p := wire.MemoryEntriesParams{Space: tc.space}
		if tc.project != "" {
			p.Projects = []string{tc.project}
		}
		client := memoryV2Caller{dataset: "example", includeAssistantOnly: tc.private, answerMost: 4096, Caller: memoryEngineCaller(func(_ context.Context, _ string, params, out any) error {
			req := params.(EntriesV2)
			if req.Scope != tc.scope || req.Topic != "" || req.Project != tc.project || req.Space != tc.space || req.Visibility != map[bool]string{true: "private", false: "shared"}[tc.private] {
				t.Fatal(req)
			}
			*out.(*json.RawMessage) = json.RawMessage(`{"contract_version":2,"dataset_id":"example","tagged":true,"entries":[]}`)
			return nil
		})}
		var answer json.RawMessage
		if err := client.Call(t.Context(), extwire.MethodMemoryEntries, p, &answer); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryLabelIsolation(t *testing.T) {
	raw := json.RawMessage(`{"tagged":true,"has_more":false,"entries":[
 {"id":"global","space":"main","visibility":"shared"},
 {"id":"work","project":"atlas","topic":"delivery","visibility":"shared_with_workers"},
 {"id":"elsewhere","project":"other","topic":"atlas","visibility":"shared"},
 {"id":"other-space","space":"team","visibility":"shared"},
 {"id":"private","visibility":"private"},
 {"id":"old","visibility":"assistant_only"},
 {"id":"old-owner","visibility":"owner_only"},
 {"id":"sensitive","categories":["health"],"visibility":"shared"},
 {"id":"unknown","visibility":"future"}]}`)
	for _, tc := range []struct {
		space, project string
		owner          bool
		want           string
	}{
		{"", "atlas", false, "global work"}, {"main", "", false, "global"}, {"", "atlas", true, "global work private old old-owner"}, {"team", "", false, "other-space"},
	} {
		p := wire.MemoryEntriesParams{Space: tc.space}
		if tc.project != "" {
			p.Projects = []string{tc.project}
		}
		page, err := decodeMemoryPage(raw, 4096, nil, &p, tc.owner)
		var ids []string
		for _, entry := range page.Entries {
			if mainSpace(entry.OriginSpace) == mainSpace(tc.space) {
				ids = append(ids, entry.ID)
			}
		}
		if err != nil || strings.Join(ids, " ") != tc.want {
			t.Fatalf("%+v: %v %v", tc, ids, err)
		}
	}
}

func TestLegacyProjectSummaryCannotBecomeShared(t *testing.T) {
	raw := json.RawMessage(`{"tagged":true,"has_more":false,"entries":[
 {"id":"old","source_ref":"project:atlas"},
 {"id":"private","source_ref":"project:atlas","project":"atlas","visibility":"owner_only"},
 {"id":"other","source_ref":"project:other","project":"atlas","visibility":"shared"},
 {"id":"work","source_ref":"project:atlas","project":"atlas","visibility":"shared"}]}`)
	page, err := decodeMemoryPage(raw, 4096, nil, &wire.MemoryEntriesParams{Projects: []string{"atlas"}}, false)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].ID != "work" {
		t.Fatal(page, err)
	}
}

func TestLegacyMemoryPageIgnoresV2Labels(t *testing.T) {
	raw := json.RawMessage(`{"tagged":true,"has_more":false,"entries":[{"id":"a","source_ref":"project:atlas","project":"atlas","space":"blue","origin_space":"main","visibility":"team"},{"id":"b","visibility":["legacy"],"project":true}]}`)
	page, err := memoryPageOf(raw, 4096)
	if err != nil || len(page.Entries) != 2 || page.Entries[0].OriginSpace != "main" {
		t.Fatalf("legacy page: %+v %v", page, err)
	}
}
func TestLocalMemoryProviderRequiresLoopback(t *testing.T) {
	p := &extension.Extension{}
	p.Record.Granted.Network = []string{"config:endpoint:http", "localhost"}
	for _, tc := range []struct {
		url   string
		local bool
	}{{"http://127.0.0.1:8080", true}, {"https://example.com", false}, {"", false}} {
		p.Record.Config, _ = json.Marshal(map[string]string{"endpoint": tc.url})
		if localMemoryProvider(p) != tc.local {
			t.Fatal(tc.url)
		}
	}
}
