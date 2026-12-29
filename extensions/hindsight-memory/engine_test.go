package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHindsightLoopbackProxyRewrite(t *testing.T) {
	u, err := url.Parse("http://127.0.0.1:18888")
	if err != nil {
		t.Fatal(err)
	}
	noProxy := &http.Client{Transport: &http.Transport{Proxy: nil}}
	if got := dialURL(t.Context(), u, noProxy).String(); got != u.String() {
		t.Fatalf("without proxy: got %q, want %q", got, u)
	}
	proxyTransport := &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) {
		if req.Context() != t.Context() {
			t.Fatal("proxy lookup lost the caller context")
		}
		return &url.URL{Scheme: "http", Host: "proxy.example:3128"}, nil
	}}
	withProxy := &http.Client{Transport: proxyTransport}
	if got := dialURL(t.Context(), u, withProxy).String(); got != "http://host.persona.internal:18888" {
		t.Fatalf("with proxy: got %q", got)
	}
	remote, _ := url.Parse("https://hindsight.example")
	if got := dialURL(t.Context(), remote, withProxy).String(); got != remote.String() {
		t.Fatalf("remote endpoint rewritten: got %q", got)
	}
}

func TestHindsightSandboxEndpointAlias(t *testing.T) {
	for _, endpoint := range []string{"http://127.0.0.1:18888", "http://host.persona.internal:18888"} {
		cfg, err := normalizeConfig(config{Endpoint: endpoint, Enabled: true, OwnerID: "test-owner"}, "")
		if err != nil {
			t.Fatalf("normalizeConfig(%q): %v", endpoint, err)
		}
		if cfg.Endpoint != endpoint {
			t.Fatalf("normalizeConfig(%q) changed endpoint to %q", endpoint, cfg.Endpoint)
		}
	}
}

type fakeBank struct {
	docs       map[string]providerDocument
	units      map[string]providerMemory
	models     map[string]providerModel
	operations map[string]string
	histories  map[string]bool
}

type fakeHindsight struct {
	mu                                        sync.Mutex
	banks                                     map[string]*fakeBank
	calls                                     []string
	recallBodies                              []map[string]json.RawMessage
	recallOrder                               []string
	beforeRecall                              func()
	pauseRetain, slowRecall, keepModelHistory bool
	failedRetain, missingOperation404         bool
	createHTTPError, retainHTTPError          int
	operationHTTPError                        int
	retainContext                             string
	observations                              [][]string
	retainTimestamp                           string
	submissions                               int
	retainStarted                             chan struct{}
}

func newFake(t *testing.T) (*fakeHindsight, *engine) {
	t.Helper()
	f := &fakeHindsight{banks: map[string]*fakeBank{}}
	s := httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(s.Close)
	cfg, err := normalizeConfig(config{Endpoint: s.URL, Enabled: true, AllowWrites: true, OwnerID: "test-owner", TimeoutSeconds: 2}, "")
	if err != nil {
		t.Fatal(err)
	}
	return f, &engine{cfg: cfg, client: newClient(t.Context(), cfg, "", s.Client()), dir: t.TempDir()}
}

func (f *fakeHindsight) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.URL.Path == "/v1/default/banks" {
		banks := []map[string]string{}
		for id := range f.banks {
			banks = append(banks, map[string]string{"bank_id": id})
		}
		answer(map[string]any{"banks": banks, "total": len(f.banks), "limit": 100, "offset": 0})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1/default/banks/")
	bankID, suffix, _ := strings.Cut(path, "/")
	suffix = "/" + suffix
	b := f.banks[bankID]
	if r.Method == http.MethodPut && suffix == "/" {
		if f.createHTTPError != 0 {
			w.WriteHeader(f.createHTTPError)
			return
		}
		if b == nil {
			b = &fakeBank{docs: map[string]providerDocument{}, units: map[string]providerMemory{}, models: map[string]providerModel{}, operations: map[string]string{}, histories: map[string]bool{}}
			f.banks[bankID] = b
		}
		answer(map[string]string{"bank_id": bankID})
		return
	}
	if b == nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case suffix == "/memories" && r.Method == http.MethodPost:
		if f.retainHTTPError != 0 {
			w.WriteHeader(f.retainHTTPError)
			return
		}
		var p struct {
			OperationID string `json:"operation_id"`
			Async       bool   `json:"async"`
			Items       []struct {
				DocumentID string `json:"document_id"`
				Timestamp  string
				Scopes     [][]string        `json:"observation_scopes"`
				Context    string            `json:"context"`
				Content    string            `json:"content"`
				Tags       []string          `json:"tags"`
				Metadata   map[string]string `json:"metadata"`
			} `json:"items"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil || !p.Async || len(p.Items) != 1 || p.OperationID == "" {
			http.Error(w, "bad request", 400)
			return
		}
		if _, exists := b.operations[p.OperationID]; !exists {
			f.submissions++
			if f.retainStarted != nil {
				select {
				case <-f.retainStarted:
				default:
					close(f.retainStarted)
				}
			}
			item := p.Items[0]
			f.retainContext = item.Context
			f.observations = item.Scopes
			f.retainTimestamp = item.Timestamp
			for id, unit := range b.units {
				if unit.DocumentID == item.DocumentID {
					delete(b.units, id)
				}
			}
			b.docs[item.DocumentID] = providerDocument{ID: item.DocumentID, BankID: bankID, OriginalText: item.Content, ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte(item.Content))), Tags: item.Tags, Metadata: item.Metadata, UnitCount: 1}
			id := "fact-" + digest([]string{bankID, item.DocumentID, item.Content})[:20]
			b.units[id] = providerMemory{ID: id, Text: item.Content, Type: "world", DocumentID: item.DocumentID, Tags: item.Tags, Metadata: item.Metadata, State: "valid"}
			b.operations[p.OperationID] = "completed"
			if f.failedRetain {
				// A terminal failure can leave a partially applied document.
				b.operations[p.OperationID] = "failed"
			}
		}
		answer(map[string]any{"success": true, "bank_id": bankID, "operation_id": p.OperationID, "async": true})
	case suffix == "/memories/recall":
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.recallBodies = append(f.recallBodies, body)
		if f.beforeRecall != nil {
			f.beforeRecall()
		}
		if f.slowRecall {
			<-r.Context().Done()
			return
		}
		units := []providerMemory{}
		// Intentionally return every valid memory. The adapter must also
		// enforce the scope and managed lineage of each provider result.
		for _, m := range b.units {
			if m.State != "invalidated" {
				units = append(units, m)
			}
		}
		if f.recallOrder != nil {
			units = units[:0]
			for _, id := range f.recallOrder {
				units = append(units, b.units[id])
			}
		}
		if strings.Contains(string(body["tags"]), "persona-document:") {
			units = slices.DeleteFunc(units, func(m providerMemory) bool { return !strings.Contains(string(body["tags"]), documentTag(m.DocumentID)) })
		}
		answer(recallResponse{Results: units, Facts: b.units})
	case suffix == "/memories/list":
		units := []providerMemory{}
		for _, m := range b.units {
			if m.State == r.URL.Query().Get("state") && hasTags(m.Tags, r.URL.Query()["tags"]) {
				units = append(units, m)
			}
		}
		answer(map[string]any{"items": units, "total": len(units), "offset": 0, "limit": 100})
	case strings.HasPrefix(suffix, "/documents/"):
		id := strings.TrimPrefix(suffix, "/documents/")
		doc, exists := b.docs[id]
		if !exists {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodDelete {
			delete(b.docs, id)
			for key, m := range b.units {
				if m.DocumentID == id || slices.Contains(m.Tags, documentTag(id)) {
					delete(b.units, key)
				}
			}
			answer(map[string]bool{"success": true})
			return
		}
		answer(doc)
	case strings.HasPrefix(suffix, "/memories/"):
		id := strings.TrimPrefix(suffix, "/memories/")
		m, exists := b.units[id]
		if !exists {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPatch {
			var patch map[string]string
			_ = json.NewDecoder(r.Body).Decode(&patch)
			if patch["text"] != "" {
				m.Text, m.Edited = patch["text"], "edited"
			}
			if patch["state"] != "" {
				m.State, m.Invalidated = patch["state"], "invalidated"
			}
			b.units[id] = m
		}
		answer(m)
	case suffix == "/mental-models" && r.Method == http.MethodPost:
		var m providerModel
		_ = json.NewDecoder(r.Body).Decode(&m)
		m.BankID, m.Content, m.Refreshed = bankID, "Synthetic model", "refreshed"
		b.models[m.ID], b.histories[m.ID] = m, true
		id := operationUUID(m.ID)
		b.operations[id] = "completed"
		answer(map[string]string{"operation_id": id, "mental_model_id": m.ID})
	case suffix == "/mental-models":
		models := []providerModel{}
		for _, m := range b.models {
			models = append(models, m)
		}
		answer(map[string]any{"items": models, "total": len(models), "limit": 100, "offset": 0})
	case strings.HasPrefix(suffix, "/mental-models/"):
		id, action, _ := strings.Cut(strings.TrimPrefix(suffix, "/mental-models/"), "/")
		if action == "history" {
			if !b.histories[id] {
				http.NotFound(w, r)
				return
			}
			answer(map[string]string{"content": "Synthetic history"})
			return
		}
		if r.Method == http.MethodDelete {
			delete(b.models, id)
			if !f.keepModelHistory {
				delete(b.histories, id)
			}
			answer(map[string]string{"status": "deleted"})
			return
		}
		m, exists := b.models[id]
		if !exists {
			http.NotFound(w, r)
			return
		}
		if action == "refresh" {
			op := operationUUID(id + "refresh")
			b.operations[op] = "completed"
			answer(map[string]string{"operation_id": op, "status": "pending"})
			return
		}
		answer(m)
	case suffix == "/operations":
		answer(map[string]any{"total": 0, "operations": []any{}})
	case strings.HasPrefix(suffix, "/operations/"):
		id, action, _ := strings.Cut(strings.TrimPrefix(suffix, "/operations/"), "/")
		if r.Method == http.MethodDelete && action == "delete" {
			delete(b.operations, id)
			answer(map[string]bool{"success": true})
			return
		}
		if f.operationHTTPError != 0 {
			w.WriteHeader(f.operationHTTPError)
			return
		}
		status, exists := b.operations[id]
		if !exists {
			if f.missingOperation404 {
				http.NotFound(w, r)
				return
			}
			status = "not_found"
		} else if f.pauseRetain {
			status = "pending"
		}
		answer(providerOperation{ID: id, Status: status})
	default:
		http.NotFound(w, r)
	}
}

func fixturePartition(dataset string) partition {
	return partition{OwnerID: "test-owner", SpaceID: "main", DatasetID: dataset}
}
func fixtureRetain(dataset, source, project, text string, revision uint64) retainRequest {
	return retainRequest{partition: fixturePartition(dataset), OperationID: fmt.Sprintf("%s-%d", source, revision), Source: sourceRef{ID: source, Revision: revision}, Scope: scope{Kind: "project", ID: project}, Visibility: "shared_with_workers", Categories: []string{}, Content: text}
}
func fixtureAccess(dataset, project string) access {
	return access{partition: fixturePartition(dataset), Scopes: []scope{{Kind: "project", ID: project}}, Visibility: []string{"shared_with_workers"}}
}
func mustComplete(t *testing.T, r receipt, err error) receipt {
	t.Helper()
	if err != nil || r.Status != "complete" {
		t.Fatalf("expected complete receipt, got %+v, %v", r, err)
	}
	return r
}
func retainComplete(t *testing.T, e *engine, p retainRequest) receipt {
	t.Helper()
	r, err := e.retain(context.Background(), p)
	return mustComplete(t, r, err)
}
func recallFixture(t *testing.T, e *engine, a access) recallResult {
	t.Helper()
	r, err := e.recall(context.Background(), recallRequest{access: a, Query: "Synthetic gate code", Limit: 20})
	if err != nil || r.Degraded != "" {
		t.Fatalf("recall: %+v %v", r, err)
	}
	return r
}

func TestHindsightBankAndScopeIsolation(t *testing.T) {
	f, e := newFake(t)
	a := fixtureRetain("alpha", "source", "atlas", "JADE-842", 1)
	b := fixtureRetain("beta", "source", "atlas", "AMBER-946", 1)
	first, second := retainComplete(t, e, a), retainComplete(t, e, b)
	if first.BankID == second.BankID || first.DocumentID != second.DocumentID {
		t.Fatal("bank partition or stable document identity failed")
	}
	retainComplete(t, e, fixtureRetain("alpha", "other", "other", "SILVER-398", 1))
	private := fixtureRetain("alpha", "private", "atlas", "PRIVATE-123", 1)
	private.Visibility = "owner_only"
	retainComplete(t, e, private)
	f.mu.Lock()
	f.banks[first.BankID].units["untagged"] = providerMemory{ID: "untagged", Text: "BRONZE-217", Type: "world", State: "valid"}
	f.mu.Unlock()
	for _, test := range []struct{ dataset, text string }{{"alpha", "JADE-842"}, {"beta", "AMBER-946"}} {
		r := recallFixture(t, e, fixtureAccess(test.dataset, "atlas"))
		if len(r.Candidates) != 1 || r.Candidates[0].Text != test.text {
			t.Fatalf("scope leaked: %+v", r)
		}
	}
	// A process with no retained ledger must never reuse an existing bank
	// and thereby bypass its source revisions or ownership.
	withoutLedger := &engine{cfg: e.cfg, client: e.client, dir: t.TempDir()}
	foreign := a
	foreign.OperationID = "lost-ledger"
	foreign.Content = "UNAUTHORIZED-REPLACEMENT"
	blocked, err := withoutLedger.retain(context.Background(), foreign)
	if err != nil || blocked.Status != "pending" || !blocked.RebuildRequired {
		t.Fatalf("existing bank reopened without ledger: %+v %v", blocked, err)
	}
	if existing := recallFixture(t, e, fixtureAccess("alpha", "atlas")); len(existing.Candidates) != 1 || existing.Candidates[0].Text != "JADE-842" {
		t.Fatal("lost ledger altered the existing bank")
	}
	f.mu.Lock()
	before := len(f.calls)
	body := f.recallBodies[len(f.recallBodies)-1]
	f.mu.Unlock()
	if body["tags"] != nil || !strings.Contains(string(body["tag_groups"]), "all_strict") || !strings.Contains(string(body["tag_groups"]), "any_strict") {
		t.Fatal("missing strict provider filter")
	}
	for _, a := range []access{{partition: fixturePartition("alpha"), Visibility: []string{"shared_with_workers"}}, {partition: fixturePartition("alpha"), Scopes: []scope{{Kind: "project", ID: "atlas"}}}} {
		r, err := e.recall(context.Background(), recallRequest{access: a, Query: "gate", Limit: 20})
		if err == nil || len(r.Candidates) != 0 {
			t.Fatal("empty authorization scope was accepted")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != before {
		t.Fatal("empty scope made a provider request")
	}
}

func TestHindsightRecallCollapsesConsolidatedFacts(t *testing.T) {
	f, e := newFake(t)
	retain := func(source, project, text string) providerMemory {
		p := fixtureRetain("default", source, project, text, 1)
		p.Source.ID, p.Source.Segment = "thread", source
		r := retainComplete(t, e, p)
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, m := range f.banks[r.BankID].units {
			if m.DocumentID == r.DocumentID {
				return m
			}
		}
		t.Fatal("missing retained fixture", source)
		return providerMemory{}
	}
	world := retain("world", "atlas", "Stop the project and close the remaining reviews.")
	experience := retain("experience", "atlas", "Archived the conversation after closing the reviews.")
	experience.Type, experience.FactType = "", "experience"
	fresh := retain("fresh", "atlas", "New decision made after consolidation.")
	other := retain("other", "atlas", "Only recalled as a source fact.")
	foreign := retain("foreign", "other", "Outside the authorized project.")
	observation := func(id string, parents ...providerMemory) providerMemory {
		m := providerMemory{ID: id, Type: "observation", Text: "Consolidated " + id}
		for _, parent := range parents {
			m.SourceFacts = append(m.SourceFacts, parent.ID)
			m.Tags = append(m.Tags, parent.Tags...)
		}
		return m
	}
	covered := observation("covered", world, experience)
	partial := observation("partial", world, other)
	standalone := observation("standalone", other)
	unauthorized := observation("unauthorized", fresh, foreign)
	unauthorized.SourceUnits = []string{fresh.ID} // The second lineage field must still be checked.
	missing := observation("missing", world)
	missing.SourceFacts = append(missing.SourceFacts, "missing-parent")
	a := fixtureAccess("default", "atlas")
	bankID, err := e.bankID(a.partition)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.recallOrder = []string{missing.ID, unauthorized.ID, covered.ID, fresh.ID, world.ID, experience.ID, partial.ID, standalone.ID}
	for _, m := range []providerMemory{experience, covered, partial, standalone, unauthorized, missing} {
		f.banks[bankID].units[m.ID] = m
	}
	f.mu.Unlock()

	want := []string{world.ID, experience.ID, fresh.ID, partial.ID, standalone.ID}
	for _, limit := range []int{5, 2} {
		result, err := e.recall(context.Background(), recallRequest{access: a, Query: "gate", Limit: limit})
		if err != nil || result.Degraded != "" || result.Truncated != (limit < len(want)) {
			t.Fatalf("recall with limit %d: %+v, %v", limit, result, err)
		}
		var ids []string
		for _, c := range result.Candidates {
			ids = append(ids, c.ID)
		}
		if !slices.Equal(ids, want[:limit]) {
			t.Fatalf("recall order with limit %d: got %v, want %v", limit, ids, want[:limit])
		}
		if result.Candidates[0].Text != world.Text || result.Candidates[1].Text != experience.Text {
			t.Fatal("consolidation lost source details", result.Candidates)
		}
	}
	env := entriesV2Params("", []string{"atlas"}, "gate")
	legacy, err := e.entries(t.Context(), env.MemoryEntriesParams)
	if err != nil || len(legacy.Entries) != 3 {
		t.Fatalf("legacy page: %+v %v", legacy, err)
	}
	page, err := e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 5 || page.Entries[0].Text != world.Text || page.Entries[1].Text != experience.Text || page.Entries[2].Text != fresh.Text {
		t.Fatalf("projected raw facts after folding: %+v, %v", page, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, refs := range [][]string{{"thread"}, {"thread"}} {
		got := page.Entries[3+i]
		if !got.Observation || got.SourceRef != refs[0] || !slices.Equal(got.SourceRefs, refs) {
			t.Fatalf("observation provenance: %+v", got)
		}
	}
	body := f.recallBodies[len(f.recallBodies)-1]
	if string(body["budget"]) != `"mid"` || string(body["max_tokens"]) != "4096" || string(body["include"]) != `{"source_facts":{"max_tokens":4096}}` {
		t.Fatalf("recall budget: %s", body)
	}
	if string(body["types"]) != `["world","experience","observation"]` || string(body["prefer_observations"]) != "false" || !strings.Contains(string(body["include"]), "source_facts") {
		t.Fatal("mixed recall must fetch both types with their lineage", body)
	}
}

func TestRetainContextReachesProvider(t *testing.T) {
	f, e := newFake(t)
	p := fixtureRetain("alpha", "source", "atlas", "VIOLET-731", 1)
	p.Context = "Project summary: Planning"
	p.Timestamp = "2026-01-01T17:52:00+05:45"
	if _, err := e.retain(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retainTimestamp != p.Timestamp {
		t.Fatal(f.retainTimestamp)
	}
	if f.retainContext != p.Context {
		t.Fatal(f.retainContext)
	}
}

func TestHindsightRetainRevisionAndResume(t *testing.T) {
	f, e := newFake(t)
	p := fixtureRetain("alpha", "source", "atlas", "VIOLET-731", 1)
	// Interrupt only after submission. A wall-clock timeout can expire
	// during bank creation, before there is a pending operation to fence.
	started := make(chan struct{})
	f.pauseRetain, f.retainStarted = true, started
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-started:
			cancel()
		case <-ctx.Done():
		}
	}()
	r, err := e.retain(ctx, p)
	select {
	case <-started:
	default:
		t.Fatal("retain did not reach the provider")
	}
	if err != nil || r.Status != "pending" || r.ProviderOperation == "" {
		t.Fatalf("timeout receipt: %+v %v", r, err)
	}
	// Recreate the adapter with its existing persisted state.
	restarted := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	newer := p
	newer.Source.Revision = 2
	newer.OperationID = "newer"
	newer.Content = "JADE-842"
	if _, err := restarted.retain(context.Background(), newer); err == nil {
		t.Fatal("new revision overtook pending write")
	}
	f.mu.Lock()
	f.pauseRetain = false
	f.mu.Unlock()
	first := retainComplete(t, restarted, p)
	if first.ProviderOperation != r.ProviderOperation {
		t.Fatal("lost acknowledgement generated another operation")
	}
	replay := p
	replay.OperationID = "replay"
	retainComplete(t, restarted, replay)
	second := retainComplete(t, restarted, newer)
	if second.DocumentID != first.DocumentID {
		t.Fatal("revision changed document identity")
	}
	if _, err := restarted.retain(context.Background(), p); err == nil {
		t.Fatal("older revision accepted")
	}
	bad := newer
	bad.Content = "CONFLICT"
	bad.OperationID = "conflicting"
	if _, err := restarted.retain(context.Background(), bad); err == nil {
		t.Fatal("same revision with different content accepted")
	}
	got := recallFixture(t, restarted, fixtureAccess("alpha", "atlas"))
	if len(got.Candidates) != 1 || got.Candidates[0].Text != "JADE-842" {
		t.Fatal("stale recall", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submissions != 2 {
		t.Fatalf("expected 2 distinct async operations, got %d", f.submissions)
	}
}

func TestHindsightPurgeReadbackAndRetry(t *testing.T) {
	f, e := newFake(t)
	p := fixtureRetain("alpha", "source", "atlas", "JADE-842", 1)
	r := retainComplete(t, e, p)
	m := reflectRequest{partition: p.partition, OperationID: "model-create", ModelID: "summary", Scope: p.Scope, Visibility: p.Visibility, Revision: 1, Name: "Summary", Query: "Gate code"}
	mr, err := e.reflect(context.Background(), m)
	mustComplete(t, mr, err)
	f.mu.Lock()
	b := f.banks[r.BankID]
	for _, fact := range b.units {
		b.units["observation-1"] = providerMemory{ID: "observation-1", Text: fact.Text, Type: "observation", Tags: fact.Tags, SourceUnits: []string{fact.ID}, State: "valid"}
		break
	}
	f.keepModelHistory = true
	f.mu.Unlock()
	purge := purgeRequest{partition: p.partition, PurgeID: "forget", Source: p.Source, Scope: p.Scope, Visibility: p.Visibility}
	pr, err := e.purge(context.Background(), purge)
	if err != nil || pr.Status != "pending" || !slices.Contains(pr.Pending, "mental_model_delete_readback") {
		t.Fatalf("purge gave premature completion: %+v %v", pr, err)
	}
	blocked, err := e.recall(context.Background(), recallRequest{access: fixtureAccess("alpha", "atlas"), Query: "gate", Limit: 20})
	if err != nil || blocked.Degraded == "" || len(blocked.Candidates) != 0 {
		t.Fatal("pending purge exposed memory")
	}
	f.mu.Lock()
	f.keepModelHistory = false
	f.mu.Unlock()
	restarted := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	pr, err = restarted.purge(context.Background(), purge)
	mustComplete(t, pr, err)
	if !slices.Contains(pr.Verified, "mental_models_and_history_404") {
		t.Fatal(pr)
	}
	pr, err = restarted.purge(context.Background(), purge)
	mustComplete(t, pr, err)
	if _, err := restarted.retain(context.Background(), p); err == nil {
		t.Fatal("purged source was resurrected")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	modelPath := "/v1/default/banks/" + r.BankID + "/mental-models/" + mr.ModelID
	for _, call := range []string{"DELETE " + modelPath, "GET " + modelPath, "GET " + modelPath + "/history"} {
		if !slices.Contains(f.calls, call) {
			t.Fatal("missing readback", call)
		}
	}
	if len(b.docs) != 0 || len(b.units) != 0 || len(b.models) != 0 || len(b.histories) != 0 || len(b.operations) != 0 {
		t.Fatal("purge left provider data")
	}
}

func TestHindsightPurgeResumesAmongUnmanagedRecords(t *testing.T) {
	f, e := newFake(t)
	p := fixtureRetain("alpha", "source", "atlas", "JADE-842", 1)
	r := retainComplete(t, e, p)
	model := reflectRequest{partition: p.partition, OperationID: "model-create", ModelID: "summary", Scope: p.Scope, Visibility: p.Visibility, Revision: 1, Name: "Summary", Query: "Gate code"}
	mr, err := e.reflect(t.Context(), model)
	mustComplete(t, mr, err)
	f.mu.Lock()
	b := f.banks[r.BankID]
	// Another writer's observation has lost its source fact.
	b.units["imported"] = providerMemory{ID: "imported", DocumentID: "imported", Text: "Imported", Type: "observation", SourceUnits: []string{"gone"}, State: "valid"}
	f.keepModelHistory = true
	f.mu.Unlock()
	purge := purgeRequest{partition: p.partition, PurgeID: "forget", Source: p.Source, Scope: p.Scope, Visibility: p.Visibility}
	pr, err := e.purge(t.Context(), purge)
	if err != nil || !slices.Contains(pr.Pending, "mental_model_delete_readback") {
		t.Fatalf("expected a pending purge: %+v, %v", pr, err)
	}
	f.mu.Lock()
	f.keepModelHistory = false
	f.mu.Unlock()
	// The host has since seen later events of the deleted source.
	purge.Source.Revision = 7
	pr, err = e.purge(t.Context(), purge)
	if mustComplete(t, pr, err).Revision != 7 {
		t.Fatalf("resumed purge: %+v", pr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, kept := b.units["imported"]; !kept || len(b.units) != 1 {
		t.Fatalf("purge touched unmanaged records: %+v", b.units)
	}
}

func TestHindsightInspectReportsUnverifiedDocument(t *testing.T) {
	f, e := newFake(t)
	inspect := func(p retainRequest) error {
		a := access{partition: p.partition, Scopes: []scope{p.Scope}, Visibility: []string{p.Visibility}}
		_, err := e.inspect(t.Context(), inspectRequest{access: a, Kind: "document", ID: p.Source.documentID()})
		return err
	}
	lost := fixtureGlobalRetain("lost", "LOST-FIXTURE", "assistant_only")
	r := retainComplete(t, e, lost)
	partial := fixtureGlobalRetain("partial", "PARTIAL-FIXTURE", "assistant_only")
	retainPendingFixture(t, f, e, partial, "failed")
	f.mu.Lock()
	b := f.banks[r.BankID]
	delete(b.docs, r.DocumentID)
	maps.DeleteFunc(b.units, func(_ string, m providerMemory) bool { return m.DocumentID == r.DocumentID })
	f.mu.Unlock()
	for _, p := range []retainRequest{lost, partial} {
		if err := inspect(p); err != errConflict {
			t.Fatalf("%s hid its data from the purge: %v", p.Source.ID, err)
		}
		pr, err := e.purge(t.Context(), purgeRequest{partition: p.partition, PurgeID: "forget-" + p.Source.ID, Source: p.Source, Scope: p.Scope, Visibility: p.Visibility})
		mustComplete(t, pr, err)
		if err := inspect(p); err != errDenied {
			t.Fatalf("%s remained after purge: %v", p.Source.ID, err)
		}
	}
	if err := inspect(fixtureGlobalRetain("never-sent", "x", "assistant_only")); err != errDenied {
		t.Fatalf("unknown document: %v", err)
	}
}

func TestHindsightTimeout(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureRetain("alpha", "source", "atlas", "JADE-842", 1))
	f.mu.Lock()
	f.slowRecall = true
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r, err := e.recall(ctx, recallRequest{access: fixtureAccess("alpha", "atlas"), Query: "gate", Limit: 20})
	if err != nil || r.Degraded != "provider_unavailable" || len(r.Candidates) != 0 {
		t.Fatalf("timeout: %+v %v", r, err)
	}
}

func TestHindsightRPCAndConfig(t *testing.T) {
	f, e := newFake(t)
	start := func(cfg config, grant bool) *exttest.Host {
		return exttest.StartWith(t, manifest, exttest.Serve(t, program(e.client.http)), func(p *wire.InitializeParams) {
			p.Config, _ = json.Marshal(cfg)
			p.Extension.DataDir = e.dir
			if !grant {
				p.Granted.Network = nil
			}
		})
	}
	for _, h := range []*exttest.Host{start(config{}, true), start(e.cfg, false)} {
		var out wire.MemoryEntriesResult
		if err := h.Call("memory.entries", wire.MemoryEntriesParams{Contribution: contributionID, Limit: 10, Projects: []string{"atlas"}, Query: "gate"}, &out); err == nil {
			t.Fatal("unconfigured or ungranted source read succeeded")
		}
	}
	if len(f.calls) != 0 {
		t.Fatal("ungranted configuration reached network")
	}
	h := start(e.cfg, true)
	other := wire.MemoryEntriesParams{Contribution: "memory", Limit: 10, Query: "gate"}
	if err := h.Call("memory.entries", other, &wire.MemoryEntriesResult{}); err == nil {
		t.Fatal("accepted another extension's contribution")
	}
	p := fixtureRetain("default", "source", "atlas", "JADE-842", 1)
	var r receipt
	if err := h.Call("memory.retain", rpcParams(p), &r); err != nil || r.Status != "complete" {
		t.Fatalf("RPC retain: %+v %v", r, err)
	}
	changed := 0
	for _, event := range h.Events() {
		if event.Name == "memory.changed" {
			var notice struct{ Contribution string }
			if json.Unmarshal(event.Params, &notice) != nil || notice.Contribution != contributionID {
				t.Fatal("cache invalidation targeted the wrong source")
			}
			changed++
		}
	}
	if changed != 2 {
		t.Fatalf("expected a fence and completion cache invalidation, got %d", changed)
	}
	var out wire.MemoryEntriesResult
	if err := h.Call("memory.entries", wire.MemoryEntriesParams{Contribution: contributionID, Limit: 10, Projects: []string{"atlas"}, Query: "gate"}, &out); err != nil || len(out.Entries) != 1 || !out.Tagged || out.Entries[0].Text != "JADE-842" {
		t.Fatalf("RPC entries: %+v %v", out, err)
	}
	if err := h.Call("memory.entries", wire.MemoryEntriesParams{Contribution: contributionID, Limit: 10, Query: "gate"}, &out); err != nil || len(out.Entries) != 0 {
		t.Fatal("legacy empty scope", out, err)
	}
	readOnly := e.cfg
	readOnly.AllowWrites = false
	if err := start(readOnly, true).Call("memory.retain", rpcParams(fixtureRetain("default", "source2", "atlas", "NO", 1)), &r); err == nil {
		t.Fatal("read-only host accepted retain")
	}
	if _, err := normalizeConfig(config{Endpoint: "https://example.com", Enabled: true, OwnerID: "owner"}, ""); err != nil {
		t.Fatal("optional key was required for an explicitly enabled HTTPS service")
	}
	if _, err := normalizeConfig(config{Endpoint: "http://example.com", Enabled: true, OwnerID: "owner"}, "synthetic-key"); err == nil {
		t.Fatal("remote plaintext accepted")
	}
}

func rpcParams[T any](p T) map[string]any {
	raw, _ := json.Marshal(p)
	var params map[string]any
	_ = json.Unmarshal(raw, &params)
	params["contribution"], params["contract_version"] = contributionID, 2
	return params
}

func fixtureGlobalRetain(source, text string, visibility string) retainRequest {
	r := fixtureRetain("default", source, "atlas", text, 1)
	r.OperationID = "global-" + source
	r.Scope = scope{Kind: "global", ID: "main"}
	r.Visibility = visibility
	return r
}

func entriesV2Params(space string, projects []string, query string) entriesEnvelope {
	return entriesEnvelope{
		MemoryEntriesParams: wire.MemoryEntriesParams{Contribution: contributionID, Limit: 50, Space: space, Projects: projects, Query: query},
		ContractVersion:     2,
		DatasetID:           "default",
	}
}

func TestHindsightEntriesMainSpaceGlobal(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureGlobalRetain("rule-main", "GLOBAL-RULE-77", "shared_with_workers"))
	retainComplete(t, e, fixtureRetain("default", "proj-source", "atlas", "PROJECT-ATLAS-1", 1))
	private := fixtureGlobalRetain("private-main", "SECRET-OWNER-99", "owner_only")
	retainComplete(t, e, private)

	// v2 main-space read with no project recalls the global/main pool only.
	out, err := e.answerEntries(context.Background(), entriesV2Params("", nil, "gate"))
	if err != nil {
		t.Fatalf("v2 main entries: %v", err)
	}
	if out.ContractVersion != 2 || out.DatasetID != "default" {
		t.Fatalf("v2 ack missing: %+v", out)
	}
	if len(out.Entries) != 1 || out.Entries[0].Text != "GLOBAL-RULE-77" {
		t.Fatalf("global/main projection: %+v", out.Entries)
	}
	g := out.Entries[0]
	if g.OriginSpace != "" || g.Where != nil || len(g.Subjects) != 0 || g.Layer != "fact" || g.Domain != "work" {
		t.Fatalf("global entry must be an unqualified main-space fact: %+v", g)
	}
	// owner_only global memory is rejected by the strict visibility grant.
	for _, ent := range out.Entries {
		if ent.Text == "SECRET-OWNER-99" {
			t.Fatal("owner_only global memory leaked into shared entries")
		}
	}

	// A bound project merges global/main with that project's scope.
	merged, err := e.answerEntries(context.Background(), entriesV2Params("", []string{"atlas"}, "gate"))
	if err != nil {
		t.Fatalf("v2 merged entries: %v", err)
	}
	texts := map[string]wire.MemoryEntry{}
	for _, ent := range merged.Entries {
		texts[ent.Text] = ent
	}
	if _, ok := texts["GLOBAL-RULE-77"]; !ok {
		t.Fatalf("global/main missing from merged page: %+v", merged.Entries)
	}
	proj, ok := texts["PROJECT-ATLAS-1"]
	if !ok {
		t.Fatalf("project memory missing from merged page: %+v", merged.Entries)
	}
	if proj.Where == nil || len(proj.Where.Places) != 1 || proj.Where.Places[0].Kind != wire.MemoryPlaceKindProject || string(proj.Where.Places[0].ID) != "atlas" {
		t.Fatalf("project entry lost its applicability line: %+v", proj.Where)
	}

	// The provider request must carry both strict scope tags.
	f.mu.Lock()
	body := f.recallBodies[len(f.recallBodies)-1]
	f.mu.Unlock()
	gTag := "persona-scope:" + digest(scope{Kind: "global", ID: "main"})
	if !strings.Contains(string(body["tag_groups"]), gTag) {
		t.Fatalf("global/main scope tag missing from provider filter: %s", body["tag_groups"])
	}
}

func TestHindsightEntriesAuthorizationBoundaries(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureGlobalRetain("rule-main", "GLOBAL-RULE-77", "shared_with_workers"))
	retainComplete(t, e, fixtureRetain("default", "proj-source", "atlas", "PROJECT-ATLAS-1", 1))

	// An authorized main-space v1 scene frame (query, empty space) recalls the
	// global/main pool even without the v2 envelope: the host derives the space
	// from the authenticated conversation and only narrows it.
	v1, err := e.answerEntries(context.Background(), entriesEnvelope{MemoryEntriesParams: wire.MemoryEntriesParams{Contribution: contributionID, Limit: 50, Query: "gate"}})
	if err != nil || len(v1.Entries) != 1 || v1.Entries[0].Text != "GLOBAL-RULE-77" {
		t.Fatalf("v1 authorized main-space query must recall global/main: %+v %v", v1, err)
	}
	// A v1 main-space frame with a bound project merges global/main + project.
	v1p, err := e.answerEntries(context.Background(), entriesEnvelope{MemoryEntriesParams: wire.MemoryEntriesParams{Contribution: contributionID, Limit: 50, Projects: []string{"atlas"}, Query: "gate"}})
	if err != nil || len(v1p.Entries) != 2 {
		t.Fatalf("v1 main+project merge changed: %+v %v", v1p, err)
	}
	// The unfiltered pool refresh (no query) stays empty on every contract.
	if noQ, err := e.answerEntries(context.Background(), entriesEnvelope{MemoryEntriesParams: wire.MemoryEntriesParams{Contribution: contributionID, Limit: 50, Projects: []string{"atlas"}}}); err != nil || len(noQ.Entries) != 0 {
		t.Fatalf("query-less pool refresh must stay empty: %+v %v", noQ, err)
	}

	// A v2 envelope for another dataset is an authorization failure.
	badDataset := entriesV2Params("", nil, "gate")
	badDataset.DatasetID = "other"
	if _, err := e.answerEntries(context.Background(), badDataset); err == nil {
		t.Fatal("mismatched v2 dataset was accepted")
	}

	// A non-main space must not widen global/main into it without a project.
	otherSpace := entriesV2Params("team-a", nil, "gate")
	if out, err := e.answerEntries(context.Background(), otherSpace); err != nil || len(out.Entries) != 0 {
		t.Fatalf("global/main leaked into non-main space: %+v %v", out, err)
	}
	// The same boundary holds for a plain v1 frame addressed to another space.
	v1Other := entriesEnvelope{MemoryEntriesParams: wire.MemoryEntriesParams{Contribution: contributionID, Limit: 50, Space: "team-a", Query: "gate"}}
	if out, err := e.answerEntries(context.Background(), v1Other); err != nil || len(out.Entries) != 0 {
		t.Fatalf("global/main leaked into v1 non-main space: %+v %v", out, err)
	}

	// Missing query fails closed without a broad semantic page.
	noQuery := entriesV2Params("", nil, "")
	if out, err := e.answerEntries(context.Background(), noQuery); err != nil || len(out.Entries) != 0 {
		t.Fatalf("empty query must return no entries: %+v %v", out, err)
	}

	// An unknown contract version is rejected.
	odd := entriesV2Params("", nil, "gate")
	odd.ContractVersion = 9
	if _, err := e.answerEntries(context.Background(), odd); err == nil {
		t.Fatal("unknown contract version accepted")
	}

	// An invalid space coordinate is rejected.
	badSpace := entriesV2Params("BAD SPACE", nil, "gate")
	if _, err := e.answerEntries(context.Background(), badSpace); err == nil {
		t.Fatal("invalid space accepted")
	}
	_ = f
}

func TestHindsightEntriesV2RPCEnvelope(t *testing.T) {
	_, e := newFake(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(e.client.http)), func(p *wire.InitializeParams) {
		p.Config, _ = json.Marshal(e.cfg)
		p.Extension.DataDir = e.dir
	})
	retainComplete(t, e, fixtureGlobalRetain("rule-rpc", "RPC-GLOBAL-42", "shared_with_workers"))
	var out entriesAnswer
	params := map[string]any{"contribution": contributionID, "limit": 50, "query": "gate", "contract_version": 2, "dataset_id": "default"}
	for _, fields := range []map[string]any{
		{"query": ""},
		{"domain": "health"},
		{"layers": []string{"portrait"}},
		{"space": "team-a"},
	} {
		request := maps.Clone(params)
		maps.Copy(request, fields)
		empty := entriesAnswer{}
		if err := h.Call("memory.entries", request, &empty); err != nil || empty.Entries == nil || len(empty.Entries) != 0 ||
			!empty.Tagged || empty.ContractVersion != 2 || empty.DatasetID != "default" {
			t.Fatalf("v2 empty page %v: %+v %v", fields, empty, err)
		}
	}
	if err := h.Call("memory.entries", params, &out); err != nil {
		t.Fatalf("v2 RPC entries: %v", err)
	}
	if out.ContractVersion != 2 || out.DatasetID != "default" || len(out.Entries) != 1 || out.Entries[0].Text != "RPC-GLOBAL-42" {
		t.Fatalf("v2 RPC answer: %+v", out)
	}
}

func TestHindsightEntriesAssistantOnlyVisibility(t *testing.T) {
	f, e := newFake(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(e.client.http)), func(p *wire.InitializeParams) {
		p.Config, _ = json.Marshal(e.cfg)
		p.Extension.DataDir = e.dir
	})
	retainComplete(t, e, fixtureGlobalRetain("main-shared", "main shared memory", "shared_with_workers"))
	retainComplete(t, e, fixtureGlobalRetain("main-assistant", "main assistant memory", "assistant_only"))
	retainComplete(t, e, fixtureGlobalRetain("main-owner", "main owner memory", "owner_only"))
	teamShared := fixtureRetain("default", "team-shared", "atlas", "team shared memory", 1)
	teamShared.SpaceID = "team-a"
	retainComplete(t, e, teamShared)
	teamAssistant := fixtureRetain("default", "team-assistant", "atlas", "team assistant memory", 1)
	teamAssistant.SpaceID, teamAssistant.Visibility = "team-a", "assistant_only"
	retainComplete(t, e, teamAssistant)

	for _, tc := range []struct {
		name          string
		space         string
		v2            bool
		include       any
		wantShared    string
		wantAssistant string
	}{
		{name: "v2_main_omitted", space: "main", v2: true, wantShared: "main shared memory"},
		{name: "v2_main_false", space: "main", v2: true, include: false, wantShared: "main shared memory"},
		{name: "v1_main_true", space: "main", include: true, wantShared: "main shared memory"},
		{name: "v2_non_main_true", space: "team-a", v2: true, include: true, wantShared: "team shared memory"},
		{name: "v2_main_true", space: "main", v2: true, include: true, wantShared: "main shared memory", wantAssistant: "main assistant memory"},
		{name: "v2_implicit_main_true", v2: true, include: true, wantShared: "main shared memory", wantAssistant: "main assistant memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"contribution": contributionID, "limit": 50, "query": "memory", "projects": []string{"atlas"}}
			if tc.space != "" {
				params["space"] = tc.space
			}
			if tc.v2 {
				params["contract_version"], params["dataset_id"] = 2, "default"
			}
			if tc.include != nil {
				params["include_assistant_only"] = tc.include
			}
			f.mu.Lock()
			recallsBefore := len(f.recallBodies)
			f.mu.Unlock()
			var out entriesAnswer
			if err := h.Call("memory.entries", params, &out); err != nil {
				t.Fatal(err)
			}
			wantTexts := []string{tc.wantShared}
			wantTags := []string{visibilityTag("shared"), visibilityTag("shared_with_workers")}
			if tc.wantAssistant != "" {
				wantTexts = append(wantTexts, tc.wantAssistant)
				wantTags = append(wantTags, visibilityTag("assistant_only"))
			}
			var gotTexts []string
			for _, entry := range out.Entries {
				gotTexts = append(gotTexts, entry.Text)
			}
			slices.Sort(gotTexts)
			slices.Sort(wantTexts)
			if !slices.Equal(gotTexts, wantTexts) {
				t.Errorf("entries texts = %v, want %v", gotTexts, wantTexts)
			}

			f.mu.Lock()
			recalls := f.recallBodies[recallsBefore:]
			f.mu.Unlock()
			if len(recalls) != 1 {
				t.Fatalf("provider recalls = %d, want 1", len(recalls))
			}
			body := recalls[0]
			var groups []struct {
				Tags  []string `json:"tags"`
				Match string   `json:"match"`
			}
			if err := json.Unmarshal(body["tag_groups"], &groups); err != nil {
				t.Fatal(err)
			}
			if len(groups) != 3 || groups[2].Match != "any_strict" || !slices.Equal(groups[2].Tags, wantTags) {
				t.Errorf("recall tag groups = %s, want visibility group %v with any_strict", body["tag_groups"], wantTags)
			}
		})
	}
}

func TestHindsightArchiveRetainRPC(t *testing.T) {
	f, e := newFake(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(e.client.http)), func(p *wire.InitializeParams) {
		p.Config, _ = json.Marshal(e.cfg)
		p.Extension.DataDir = e.dir
	})
	var advertised struct {
		Contributes struct {
			MemorySources []struct {
				ID      string   `json:"id"`
				Methods []string `json:"methods"`
			} `json:"memory_sources"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &advertised); err != nil {
		t.Fatal(err)
	}
	sources := advertised.Contributes.MemorySources
	if len(sources) != 1 || sources[0].ID != "hindsight-memory" || !slices.Contains(sources[0].Methods, "retain") {
		t.Fatalf("retain not advertised: %+v", sources)
	}
	p := fixtureGlobalRetain("archive-source", "ARCHIVE-PRIVATE-FIXTURE", "assistant_only")
	p.Source.Segment, p.Source.Revision = "archive-segment", 42
	p.Timestamp = "2026-12-23T03:37:00Z"
	p.Categories = []string{}
	for range 2 {
		var r receipt
		if err := h.Call("memory.retain", rpcParams(p), &r); err != nil || r.Status != "complete" ||
			r.OperationID != p.OperationID || r.Revision != p.Source.Revision || r.DocumentID != p.Source.documentID() || len(r.Pending) != 0 {
			t.Fatalf("archive retain receipt: %+v %v", r, err)
		}
	}
	f.mu.Lock()
	submissions := f.submissions
	f.mu.Unlock()
	if submissions != 1 {
		t.Fatalf("retry submitted %d provider writes", submissions)
	}
	var out entriesAnswer
	if err := h.Call("memory.entries", entriesV2Params("", nil, "gate"), &out); err != nil || len(out.Entries) != 0 {
		t.Fatalf("archive content reached the shared entries read: %+v %v", out, err)
	}
}

func TestHindsightArchiveRetainRecoversPreviousReceipt(t *testing.T) {
	f, e := newFake(t)
	previous := fixtureGlobalRetain("previous-archive", "PREVIOUS-PRIVATE-FIXTURE", "assistant_only")
	next := fixtureGlobalRetain("next-archive", "NEXT-PRIVATE-FIXTURE", "assistant_only")
	next.Source.Revision = previous.Source.Revision + 1
	f.pauseRetain = true
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	pending, err := e.retain(ctx, previous)
	cancel()
	if err != nil || pending.Status != "pending" || pending.ProviderOperation == "" {
		t.Fatalf("previous write did not leave a pending receipt: %+v %v", pending, err)
	}
	assertBusy := func() {
		t.Helper()
		if r, err := e.retain(t.Context(), next); err != errBusy {
			t.Fatalf("next write accepted before verification: %+v %v", r, err)
		}
	}
	assertBusy()

	f.mu.Lock()
	f.pauseRetain = false
	docs := f.banks[pending.BankID].docs
	original := docs[pending.DocumentID]
	unverified := original
	unverified.ContentHash = "mismatched hash"
	docs[pending.DocumentID] = unverified
	f.mu.Unlock()
	assertBusy()
	f.mu.Lock()
	docs[pending.DocumentID] = original
	f.mu.Unlock()

	retainComplete(t, e, next)
	recovered := retainComplete(t, e, previous)
	if recovered.ProviderOperation != pending.ProviderOperation || recovered.Revision != previous.Source.Revision {
		t.Fatalf("unexpected recovered receipt: %+v", recovered)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submissions != 2 {
		t.Fatalf("expected exactly one submission per revision, got %d", f.submissions)
	}
}

func retainPendingFixture(t *testing.T, f *fakeHindsight, e *engine, p retainRequest, status string) receipt {
	t.Helper()
	f.mu.Lock()
	f.pauseRetain = status == "pending"
	f.failedRetain = status == "failed"
	if status == "not_found" {
		f.retainHTTPError = http.StatusServiceUnavailable
	}
	f.mu.Unlock()
	ctx := t.Context()
	if status == "pending" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
	}
	r, err := e.retain(ctx, p)
	if err != nil || r.Status != "pending" || r.ProviderOperation == "" {
		t.Fatalf("expected a pending retain, got %+v, %v", r, err)
	}
	f.mu.Lock()
	f.retainHTTPError = 0
	f.failedRetain = false
	f.mu.Unlock()
	return r
}

func TestHindsightRetainRecoversLostSubmission(t *testing.T) {
	for _, lookup := range []string{"not_found", "http_404"} {
		t.Run(lookup, func(t *testing.T) {
			f, e := newFake(t)
			seed := fixtureGlobalRetain("project:x", "COMMITTED-FIXTURE", "assistant_only")
			retainComplete(t, e, seed)
			previous := seed
			previous.Source.Revision++
			previous.OperationID, previous.Content = "abandoned-write", "ABANDONED-FIXTURE"
			pending := retainPendingFixture(t, f, e, previous, "not_found")
			f.mu.Lock()
			f.missingOperation404 = lookup == "http_404"
			f.mu.Unlock()

			next := previous
			next.Source.Revision++
			next.OperationID, next.Content = "newer-write", "CURRENT-FIXTURE"
			r := retainComplete(t, e, next)
			if r.ProviderOperation == pending.ProviderOperation {
				t.Fatalf("new delivery reused the abandoned provider operation: %+v", r)
			}
			if _, err := e.retain(t.Context(), previous); err != errConflict {
				t.Fatalf("superseded retain: %v", err)
			}
			a := access{partition: next.partition, Scopes: []scope{next.Scope}, Visibility: []string{next.Visibility}}
			// The legacy global scope does not authorize the project in the source ID.
			if got := recallFixture(t, e, a); len(got.Candidates) != 0 {
				t.Fatalf("replacement visible without project grant: %+v", got)
			}
			a.Scopes = append(a.Scopes, scope{"project", "x"})
			got := recallFixture(t, e, a)
			if len(got.Candidates) != 1 || got.Candidates[0].Text != next.Content {
				t.Fatalf("recall after replacement: %+v", got)
			}
		})
	}
}

func TestHindsightRetainRetriesFailedOperation(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("chat", "RETRY-FIXTURE", "assistant_only")
	first := retainPendingFixture(t, f, e, p, "failed")
	restarted := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	second := retainPendingFixture(t, f, restarted, p, "failed")
	r := retainComplete(t, restarted, p)
	if first.ProviderOperation == second.ProviderOperation || r.ProviderOperation == first.ProviderOperation || r.ProviderOperation == second.ProviderOperation || r.OperationID != p.OperationID {
		t.Fatalf("expected a fresh provider ID for each attempt: %+v, %+v, %+v", first, second, r)
	}
	if replay := retainComplete(t, restarted, p); replay.ProviderOperation != r.ProviderOperation {
		t.Fatalf("completed receipt changed on replay: %+v", replay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submissions != 3 {
		t.Fatalf("got %d provider submissions, want 3", f.submissions)
	}
}

func TestHindsightRecallReconcilesAbandonedRetain(t *testing.T) {
	for _, status := range []string{"not_found", "failed", "completed"} {
		t.Run(status, func(t *testing.T) {
			f, e := newFake(t)
			seed := fixtureGlobalRetain("seed", "COMMITTED-FIXTURE", "assistant_only")
			retainComplete(t, e, seed)
			p := fixtureGlobalRetain("project:x", "ABANDONED-FIXTURE", "assistant_only")
			pendingStatus := status
			if status == "completed" {
				pendingStatus = "pending"
			}
			pending := retainPendingFixture(t, f, e, p, pendingStatus)
			f.mu.Lock()
			f.pauseRetain = false
			f.mu.Unlock()

			a := access{partition: seed.partition, Scopes: []scope{seed.Scope}, Visibility: []string{"shared_with_workers", "assistant_only"}}
			// Grant project access before reconciliation so the pending write
			// cannot be hidden by the project filter alone.
			global := a
			a.Scopes = append(a.Scopes, scope{"project", "x"})
			got := recallFixture(t, e, a)
			want := []string{seed.Content}
			if status == "completed" {
				want = append(want, p.Content)
			}
			var texts []string
			for _, c := range got.Candidates {
				texts = append(texts, c.Text)
			}
			slices.Sort(texts)
			slices.Sort(want)
			if status == "completed" {
				// A completed provider operation is still uncommitted until a
				// retain retry verifies its document and receipt.
				want = []string{seed.Content}
			}
			if !slices.Equal(texts, want) {
				t.Fatalf("recall after %s retain: got %v, want %v", status, texts, want)
			}
			if status == "completed" {
				r := retainComplete(t, e, p)
				if r.ProviderOperation != pending.ProviderOperation {
					t.Fatalf("retain retry generated a different operation: %+v", r)
				}
				got = recallFixture(t, e, a)
				if len(got.Candidates) != 2 {
					t.Fatalf("committed retain was not visible after retry: %+v", got)
				}
				if got := recallFixture(t, e, global); len(got.Candidates) != 1 || got.Candidates[0].Text != seed.Content {
					t.Fatalf("retry widened global access: %+v", got)
				}
			}
		})
	}
}

func TestHindsightPurgeReconcilesAbandonedRetain(t *testing.T) {
	for _, status := range []string{"not_found", "failed", "completed"} {
		t.Run(status, func(t *testing.T) {
			f, e := newFake(t)
			retainComplete(t, e, fixtureGlobalRetain("seed", "UNRELATED-FIXTURE", "assistant_only"))
			p := fixtureGlobalRetain("chat", "FORGET-FIXTURE", "assistant_only")
			pendingStatus := status
			if status == "completed" {
				pendingStatus = "pending"
			}
			pending := retainPendingFixture(t, f, e, p, pendingStatus)
			purge := purgeRequest{partition: p.partition, PurgeID: "forget", Source: p.Source, Scope: p.Scope, Visibility: p.Visibility}
			purge.Source.Revision++
			if status == "completed" {
				if r, err := e.purge(t.Context(), purge); err != errBusy {
					t.Fatalf("purge passed a still-pending retain: %+v, %v", r, err)
				}
				f.mu.Lock()
				f.pauseRetain = false
				f.mu.Unlock()
			}

			r, err := e.purge(t.Context(), purge)
			if !slices.Contains(mustComplete(t, r, err).Verified, "operations_absent") {
				t.Fatalf("purge skipped operation readback: %+v", r)
			}
			if _, err := e.retain(t.Context(), p); err != errConflict {
				t.Fatalf("purged source could be retained again: %v", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			bank := f.banks[pending.BankID]
			if _, exists := bank.docs[pending.DocumentID]; exists {
				t.Fatal("purge left the document")
			}
			if _, exists := bank.operations[pending.ProviderOperation]; exists {
				t.Fatal("purge left the provider operation")
			}
		})
	}
}

func TestHindsightRecallReadsCommittedDuringUnresolvedRetain(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("chat", "PENDING-FIXTURE", "assistant_only")
	retainPendingFixture(t, f, e, p, "pending")
	a := access{partition: p.partition, Scopes: []scope{p.Scope}, Visibility: []string{p.Visibility}}
	assertReadable := func(want int) {
		t.Helper()
		r, err := e.recall(t.Context(), recallRequest{access: a, Query: "fixture", Limit: 10})
		if err != nil || r.Degraded != "" || len(r.Candidates) != want {
			t.Fatalf("unresolved retain read: %+v, %v", r, err)
		}
	}
	assertReadable(0)
	f.mu.Lock()
	f.pauseRetain = false
	f.operationHTTPError = http.StatusServiceUnavailable
	f.mu.Unlock()
	assertReadable(0)
	f.mu.Lock()
	f.operationHTTPError = 0
	f.mu.Unlock()
	locked, err := e.openBank(t.Context(), p.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	assertReadable(0)
	locked.close()
	assertReadable(0)
	retainComplete(t, e, p)
	if got := recallFixture(t, e, a); len(got.Candidates) != 1 {
		t.Fatalf("recall after committing the retain: %+v", got)
	}
}

func TestHindsightPurgeAfterFailedBankCreation(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("chat", "FORGET-FIXTURE", "assistant_only")
	f.mu.Lock()
	f.createHTTPError = http.StatusServiceUnavailable
	f.mu.Unlock()
	pending, err := e.retain(t.Context(), p)
	if err != nil || pending.Status != "pending" || !slices.Contains(pending.Pending, "bank_create") {
		t.Fatalf("expected a pending bank creation, got %+v, %v", pending, err)
	}
	f.mu.Lock()
	f.createHTTPError = 0
	f.mu.Unlock()

	purge := purgeRequest{partition: p.partition, PurgeID: "forget", Source: p.Source, Scope: p.Scope, Visibility: p.Visibility}
	r, err := e.purge(t.Context(), purge)
	if !slices.Contains(mustComplete(t, r, err).Verified, "bank_absent") {
		t.Fatalf("purge skipped bank readback: %+v", r)
	}
	if _, err := e.retain(t.Context(), p); err != errConflict {
		t.Fatalf("purged source could be retained again: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.banks) != 0 || f.submissions != 0 {
		t.Fatal("purge created a bank or submitted a retain")
	}
}

func TestHindsightEntriesDuringPrivateRetain(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureGlobalRetain("shared", "SHARED-FIXTURE", "shared_with_workers"))
	private := fixtureGlobalRetain("private-archive", "PRIVATE-FIXTURE", "assistant_only")
	retainComplete(t, e, private)
	b, err := e.openBank(t.Context(), private.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	in := &intent{
		Kind: "retain", ID: "next-private-revision",
		Scope: private.Scope, Visibility: private.Visibility, DocumentID: private.Source.documentID(),
	}
	if err := b.begin(in); err != nil {
		t.Fatal(err)
	}

	query := entriesV2Params("", nil, "gate")
	out, err := e.answerEntries(t.Context(), query)
	if err != nil || len(out.Entries) != 1 || out.Entries[0].Text != "SHARED-FIXTURE" {
		t.Fatalf("shared query during private retain: %+v %v", out, err)
	}
	in.Visibility = "shared_with_workers"
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	out, err = e.answerEntries(t.Context(), query)
	if err != nil || len(out.Entries) != 1 {
		t.Fatalf("shared query during normal retain: %+v %v", out, err)
	}
	in.Visibility, in.Kind = private.Visibility, "purge"
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	out, err = e.answerEntries(t.Context(), query)
	if err == nil || len(out.Entries) != 0 {
		t.Fatalf("purge fence was not enforced: %+v %v", out, err)
	}

	in.Kind = "retain"
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.beforeRecall = func() {
		b.state.Generation++
		if err := b.save(); err != nil {
			t.Error(err)
		}
	}
	f.mu.Unlock()
	out, err = e.answerEntries(t.Context(), query)
	if err != nil || len(out.Entries) != 1 {
		t.Fatalf("generation change during retain blocked reads: %+v %v", out, err)
	}
}

func TestHindsightEntriesDuringSlowRetainReturnsCommittedRecords(t *testing.T) {
	f, e := newFake(t)
	committed := fixtureGlobalRetain("committed", "COMMITTED-DURING-SLOW-RETAIN", "shared_with_workers")
	retainComplete(t, e, committed)
	pending := fixtureGlobalRetain("pending", "UNCOMMITTED-DURING-SLOW-RETAIN", "shared_with_workers")
	started := make(chan struct{})
	f.mu.Lock()
	f.pauseRetain = true
	f.retainStarted = started
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	done := make(chan struct{})
	var pendingReceipt receipt
	var retainErr error
	go func() {
		pendingReceipt, retainErr = e.retain(ctx, pending)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("retain did not reach the slow provider operation")
	}
	readCtx, readCancel := context.WithTimeout(t.Context(), time.Second)
	startedAt := time.Now()
	out, err := e.answerEntries(readCtx, entriesV2Params("", nil, "slow retain"))
	readCancel()
	if elapsed := time.Since(startedAt); elapsed >= 750*time.Millisecond {
		t.Fatalf("entries waited for retain HTTP work: %s", elapsed)
	}
	if err != nil || len(out.Entries) != 1 || out.Entries[0].Text != committed.Content {
		t.Fatalf("entries during slow retain: %+v %v", out, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("slow retain did not return after cancellation")
	}
	if retainErr != nil || pendingReceipt.Status != "pending" {
		t.Fatalf("slow retain receipt: %+v %v", pendingReceipt, retainErr)
	}
	f.mu.Lock()
	f.pauseRetain = false
	f.retainStarted = nil
	f.mu.Unlock()
}

func TestHindsightEntriesFiltersPendingAndFailedRetainArtifacts(t *testing.T) {
	f, e := newFake(t)
	committed := fixtureGlobalRetain("committed", "COMMITTED-FILTER-FIXTURE", "shared_with_workers")
	retainComplete(t, e, committed)
	pending := fixtureGlobalRetain("pending", "PENDING-FILTER-FIXTURE", "shared_with_workers")
	started := make(chan struct{})
	f.mu.Lock()
	f.pauseRetain = true
	f.retainStarted = started
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	done := make(chan struct{})
	var pendingReceipt receipt
	var pendingErr error
	go func() {
		pendingReceipt, pendingErr = e.retain(ctx, pending)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("pending retain did not reach the provider")
	}
	out, err := e.answerEntries(t.Context(), entriesV2Params("", nil, "filter"))
	if err != nil || len(out.Entries) != 1 || out.Entries[0].Text != committed.Content {
		t.Fatalf("pending retain leaked into entries: %+v %v", out, err)
	}
	cancel()
	<-done
	if pendingErr != nil || pendingReceipt.Status != "pending" {
		t.Fatalf("pending retain receipt: %+v %v", pendingReceipt, pendingErr)
	}
	f.mu.Lock()
	f.pauseRetain = false
	f.retainStarted = nil
	f.failedRetain = true
	f.mu.Unlock()
	bank, err := e.openBank(t.Context(), pending.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := bank.abandonRetain(providerOperation{ID: pendingReceipt.ProviderOperation, Status: "failed"}); err != nil {
		bank.close()
		t.Fatal(err)
	}
	bank.close()
	failed := fixtureGlobalRetain("failed", "FAILED-FILTER-FIXTURE", "shared_with_workers")
	failedReceipt, err := e.retain(t.Context(), failed)
	if err != nil || failedReceipt.Status != "pending" {
		t.Fatalf("failed retain did not leave a pending receipt: %+v %v", failedReceipt, err)
	}
	f.mu.Lock()
	f.failedRetain = false
	f.mu.Unlock()
	bank, err = e.openBank(t.Context(), failed.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := bank.reconcileRetain(t.Context(), false); err != nil {
		bank.close()
		t.Fatal(err)
	}
	bank.close()
	out, err = e.answerEntries(t.Context(), entriesV2Params("", nil, "filter"))
	if err != nil || len(out.Entries) != 1 || out.Entries[0].Text != committed.Content {
		t.Fatalf("failed retain artifact leaked into entries: %+v %v", out, err)
	}
}

func TestHindsightEntriesBlockedDuringPurgeIntent(t *testing.T) {
	f, e := newFake(t)
	committed := fixtureGlobalRetain("purge-fence", "PURGE-FENCE-FIXTURE", "shared_with_workers")
	receipt := retainComplete(t, e, committed)
	bank, err := e.openBank(t.Context(), committed.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	doc := bank.state.Documents[receipt.DocumentID]
	if err := bank.begin(&intent{Kind: "purge", ID: "purge-fence", Fingerprint: "purge-fence", Scope: doc.Scope, Visibility: doc.Visibility, DocumentID: receipt.DocumentID, Document: &doc}); err != nil {
		bank.close()
		t.Fatal(err)
	}
	bank.release()
	before := len(f.recallBodies)
	out, err := e.answerEntries(t.Context(), entriesV2Params("", nil, "purge fence"))
	if err == nil || len(out.Entries) != 0 {
		t.Fatalf("purge intent did not block entries: %+v %v", out, err)
	}
	f.mu.Lock()
	after := len(f.recallBodies)
	f.mu.Unlock()
	if after != before {
		t.Fatal("purge fence still queried Hindsight")
	}
}

func TestHindsightRetainSingleFlightWhileEntriesRead(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureGlobalRetain("seed", "SINGLE-FLIGHT-SEED", "shared_with_workers"))
	first := fixtureGlobalRetain("first", "SINGLE-FLIGHT-FIRST", "shared_with_workers")
	started := make(chan struct{})
	f.mu.Lock()
	f.pauseRetain = true
	f.retainStarted = started
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	done := make(chan struct{})
	go func() {
		_, _ = e.retain(ctx, first)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("first retain did not reach the provider")
	}
	second := fixtureGlobalRetain("second", "SINGLE-FLIGHT-SECOND", "shared_with_workers")
	if _, err := e.retain(t.Context(), second); err != errBusy {
		t.Fatalf("concurrent retain was not fenced: %v", err)
	}
	cancel()
	<-done
	f.mu.Lock()
	f.pauseRetain = false
	f.retainStarted = nil
	f.mu.Unlock()
	retainComplete(t, e, first)
	retainComplete(t, e, second)
}

func TestHindsightEntriesV1MainSceneRPC(t *testing.T) {
	_, e := newFake(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(e.client.http)), func(p *wire.InitializeParams) {
		p.Config, _ = json.Marshal(e.cfg)
		p.Extension.DataDir = e.dir
	})
	retainComplete(t, e, fixtureGlobalRetain("rule-v1-scene", "V1-SCENE-MAIN-7", "shared_with_workers"))
	var out wire.MemoryEntriesResult
	// The host's legacy scene path sends the authenticated main-space query
	// without contract_version; the extension must still answer global/main.
	params := map[string]any{"contribution": contributionID, "limit": 50, "query": "gate", "space": ""}
	if err := h.Call("memory.entries", params, &out); err != nil {
		t.Fatalf("v1 main scene RPC: %v", err)
	}
	if len(out.Entries) != 1 || out.Entries[0].Text != "V1-SCENE-MAIN-7" || out.Entries[0].OriginSpace != "" {
		t.Fatalf("v1 main scene answer: %+v", out)
	}
}

func TestHindsightNoRuleMirrorOrModelRoutes(t *testing.T) {
	var manifest struct {
		Permissions struct{ Hub []string }
		Contributes struct{ Connectors []json.RawMessage }
	}
	if err := json.Unmarshal(authorManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	handlers := program(nil).Namespaces
	if len(manifest.Permissions.Hub) != 0 || len(manifest.Contributes.Connectors) != 0 || handlers["connector"] != nil {
		t.Fatal("unexpected ledger access or connector")
	}
	for _, method := range []string{"models.read", "models.refresh", "reflect", "inspect", "mutate"} {
		_, err := handlers["memory"](t.Context(), method, json.RawMessage(`{"contribution":"hindsight-memory","contract_version":2}`))
		if rpcErr, ok := err.(*ext.Error); !ok || rpcErr.Code != wire.ErrorCodeUnknownMethod {
			t.Fatal("unexpected model method", method, err)
		}
	}
}

func TestHindsightPurgeSkipsUnmanagedModel(t *testing.T) {
	f, e := newFake(t)
	doc := fixtureGlobalRetain("one", "First", "shared_with_workers")
	other := fixtureGlobalRetain("two", "Second", "shared_with_workers")
	r := retainComplete(t, e, doc)
	retainComplete(t, e, other)
	const id = "native-model"
	f.mu.Lock()
	b := f.banks[r.BankID]
	b.models[id] = providerModel{ID: id, BankID: r.BankID}
	b.histories[id] = true
	f.mu.Unlock()

	req := purgeRequest{partition: doc.partition, PurgeID: "forget-one", Source: doc.Source, Scope: doc.Scope, Visibility: doc.Visibility}
	pr, err := e.purge(t.Context(), req)
	mustComplete(t, pr, err)
	f.mu.Lock()
	intact := b.models[id].ID == id && b.histories[id]
	delete(b.models, id)
	f.mu.Unlock()
	if !intact || pr.RebuildRequired {
		t.Fatal("unmanaged model deleted or bank fenced", pr)
	}
	restarted := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	pr, err = restarted.purge(t.Context(), req)
	mustComplete(t, pr, err)
	page, err := restarted.answerEntries(t.Context(), entriesV2Params("", nil, "Second"))
	if err != nil || len(page.Entries) != 1 || page.Entries[0].SourceRef != other.Source.ID {
		t.Fatalf("unexpected post-purge page: %+v %v", page, err)
	}
	retainComplete(t, restarted, fixtureGlobalRetain("three", "Third", "shared_with_workers"))
}

func TestHindsightRecallScorePolicy(t *testing.T) {
	literal := providerMemory{Scores: &recallScores{}, Text: "記憶検索の結果"} // i18n-ignore: provider text
	if !literal.supportsQuery("記憶検索") || literal.supportsQuery("") {    // i18n-ignore: query
		t.Fatal("expected a nonempty literal match without a keyword score")
	}
	f, e := newFake(t)
	r := retainComplete(t, e, fixtureRetain("default", "world", "atlas", "Orchard irrigation schedule", 1))
	a := fixtureAccess("default", "atlas")
	for _, tc := range []struct {
		scores string
		want   int
	}{
		{"null", 1},
		{`{"final":1.09,"semantic":0.82,"keyword":null,"reranker":null}`, 0},
		{`{"final":1.09,"keyword":0}`, 0},
		{`{"final":1.09,"keyword":0.1,"reranker":null}`, 1},
		{`{"final":0.001,"reranker":0.001,"keyword":null}`, 1},
	} {
		var scores *recallScores
		if err := json.Unmarshal([]byte(tc.scores), &scores); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		for id, m := range f.banks[r.BankID].units {
			m.Scores = scores
			f.banks[r.BankID].units[id] = m
		}
		f.mu.Unlock()
		if got := len(recallFixture(t, e, a).Candidates); got != tc.want {
			t.Errorf("scores %s: got %d, want %d", tc.scores, got, tc.want)
		}
	}
}

func TestHindsightRecallOptions(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureRetain("default", "world", "atlas", "Synthetic gate code", 1))
	for _, tc := range []struct{ settings, rerank, floor string }{
		{`{}`, `{"prune":true}`, ""},
		{`{"recall_rerank_prune":false,"recall_min_score":1.08}`, `{"prune":false}`, `{"final":1.08}`},
	} {
		cfg := config{Endpoint: e.cfg.Endpoint, Enabled: true, OwnerID: e.cfg.OwnerID}
		if err := json.Unmarshal([]byte(tc.settings), &cfg); err != nil {
			t.Fatal(err)
		}
		var err error
		e.cfg, err = normalizeConfig(cfg, "")
		if err != nil {
			t.Fatal(err)
		}
		recallFixture(t, e, fixtureAccess("default", "atlas"))
		f.mu.Lock()
		body := f.recallBodies[len(f.recallBodies)-1]
		f.mu.Unlock()
		if string(body["rerank"]) != tc.rerank || string(body["min_scores"]) != tc.floor {
			t.Errorf("unexpected options for %s: %s %s", tc.settings, body["rerank"], body["min_scores"])
		}
	}
	negative := -0.1
	if _, err := normalizeConfig(config{RecallMinScore: &negative}, ""); err == nil {
		t.Fatal("accepted negative minimum")
	}
}
