package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (e *engine) configuredPartition(space string) partition {
	cfg := e.currentConfig()
	return partition{OwnerID: cfg.OwnerID, SpaceID: space, DatasetID: cfg.DatasetID}
}

// A missing scores object is a legacy response. In passthrough mode the
// fused rank alone does not distinguish a relevant hit from a nearest neighbor.
type recallScores struct {
	Reranker *float64 `json:"reranker"`
	Keyword  *float64 `json:"keyword"`
}

type providerMemory struct {
	Scores      *recallScores     `json:"scores,omitempty"`
	ID          string            `json:"id"`
	Text        string            `json:"text"`
	Type        string            `json:"type"`
	FactType    string            `json:"fact_type"`
	DocumentID  string            `json:"document_id"`
	Tags        []string          `json:"tags"`
	Metadata    map[string]string `json:"metadata"`
	SourceFacts []string          `json:"source_fact_ids"`
	SourceUnits []string          `json:"source_memory_ids"`
	Mentioned   string            `json:"mentioned_at"`
	State       string            `json:"state"`
	Edited      string            `json:"edited_at"`
	Invalidated string            `json:"invalidated_at"`
}

func (m providerMemory) supportsQuery(query string) bool {
	s := m.Scores
	if s == nil || s.Reranker != nil || (s.Keyword != nil && *s.Keyword > 0) {
		return true
	}
	// The keyword arm can miss a literal phrase in unsegmented text.
	return utf8.RuneCountInString(query) >= 2 && strings.Contains(m.Text, query)
}

func (m providerMemory) kind() string {
	if m.Type != "" {
		return m.Type
	}
	return m.FactType
}

func (m providerMemory) parents() []string {
	if len(m.SourceFacts) == 0 {
		return m.SourceUnits
	}
	if len(m.SourceUnits) == 0 {
		return m.SourceFacts
	}
	// If both representations are present, neither may hide a parent.
	return slices.Concat(m.SourceUnits, m.SourceFacts)
}

type candidate struct {
	Space      string      `json:"space,omitempty"`
	Project    string      `json:"project,omitempty"`
	Topic      string      `json:"topic,omitempty"`
	ID         string      `json:"id"`
	Text       string      `json:"text"`
	Kind       string      `json:"kind"`
	Scope      scope       `json:"scope"`
	Visibility string      `json:"visibility"`
	Categories []string    `json:"categories"`
	Sources    []sourceRef `json:"source_refs"`
	Revision   string      `json:"revision"`
	Mentioned  string      `json:"mentioned_at,omitempty"`
}

func (b *bank) readMemory(ctx context.Context, id string) (providerMemory, error) {
	var m providerMemory
	if !providerIDPattern.MatchString(id) {
		return m, invalid("Invalid memory ID.")
	}
	err := b.client.request(ctx, http.MethodGet, b.path+"/memories/"+id, nil, &m)
	if err == nil && m.ID != id {
		err = errConflict
	}
	return m, err
}

func (b *bank) factDocument(a access, m providerMemory) (documentRecord, bool) {
	d, ok := b.state.Documents[m.DocumentID]
	// Scope, partition and visibility are the hard boundary; the topic check
	// below only narrows an already authorized document.
	return d, ok && a.allowsDocument(d) && (m.kind() == "world" || m.kind() == "experience") && (m.State == "" || m.State == "valid") && d.matchesMetadata(m.Metadata) && hasTags(m.Tags, d.tags())
}

func (b *bank) candidate(a access, m providerMemory, facts map[string]providerMemory) (candidate, bool) {
	if !providerIDPattern.MatchString(m.ID) || strings.TrimSpace(m.Text) == "" || (m.State != "" && m.State != "valid") {
		return candidate{}, false
	}
	c := candidate{ID: m.ID, Text: m.Text, Mentioned: m.Mentioned, Categories: []string{}}
	if m.kind() == "observation" {
		c.Kind = "entity_state"
		parents := m.parents()
		if len(parents) == 0 {
			return c, false
		}
		var first documentRecord
		documentOnly := b.client != nil && b.client.documentOnly
		for i, id := range parents {
			fact, ok := facts[id]
			if !ok || fact.ID != id || !providerIDPattern.MatchString(id) {
				return c, false
			}
			d, ok := b.factDocument(a, fact)
			if !ok || !hasTags(m.Tags, d.observationTags()) {
				return c, false
			}
			if !d.SourceScoped && !hasTags(m.Tags, d.tags()) {
				return c, false
			}
			if i == 0 {
				first = d
				c.Project = d.projectID()
				c.Topic, c.Scope, c.Visibility = d.knowledgeTopic(), d.Scope, d.Visibility
			}
			if (documentOnly || first.DocumentOnly || d.DocumentOnly) && first.Source.documentID() != fact.DocumentID {
				return c, false
			}
			if first.SourceScoped != d.SourceScoped || d.SourceScoped && (first.Source.ID != d.Source.ID || first.Epoch != d.Epoch) {
				return c, false
			}
			if c.Topic != d.knowledgeTopic() {
				c.Topic = ""
			}
			if c.Project != d.projectID() || c.Scope != d.Scope || c.Visibility != d.Visibility {
				return c, false
			}
			if !slices.Contains(c.Sources, d.Source) {
				c.Sources = append(c.Sources, d.Source)
			}
			for _, category := range d.Categories {
				if !slices.Contains(c.Categories, category) {
					c.Categories = append(c.Categories, category)
				}
			}
		}
	} else {
		d, ok := b.factDocument(a, m)
		if !ok {
			return c, false
		}
		c.Kind = "fact"
		if m.kind() == "experience" {
			c.Kind = "experience"
		}
		c.Project = d.projectID()
		c.Topic = d.knowledgeTopic()
		c.Scope, c.Visibility, c.Categories, c.Sources = d.Scope, d.Visibility, d.Categories, []sourceRef{d.Source}
	}
	c.Revision = b.memoryRevision(m, c.Sources)
	return c, true
}

func (b *bank) memoryRevision(m providerMemory, sources []sourceRef) string {
	// Recall omits edit timestamps. The persisted bank generation also
	// prevents an ABA edit from making an older revision valid again.
	state := m.State
	if state == "" {
		state = "valid"
	}
	return digest([]any{m.ID, m.Text, state, sources, b.state.Generation})
}

type recallRequest struct {
	access
	Query     string `json:"query"`
	Limit     int    `json:"limit"`
	MaxTokens int    `json:"max_tokens,omitempty"`
}

type recallResult struct {
	Candidates []candidate `json:"candidates"`
	Degraded   string      `json:"degraded,omitempty"`
	Truncated  bool        `json:"truncated,omitempty"`
}

type recallResponse struct {
	Results []providerMemory          `json:"results"`
	Facts   map[string]providerMemory `json:"source_facts"`
}

func (b *bank) recallCandidates(a access, res recallResponse, query string) []candidate {
	type match struct {
		candidate
		parents []string
	}
	var matches []match
	rawFacts := make(map[string]candidate)
	for _, m := range res.Results {
		if !m.supportsQuery(query) {
			continue
		}
		c, allowed := b.candidate(a, m, res.Facts)
		if !allowed {
			continue
		}
		if c.Kind == "entity_state" {
			matches = append(matches, match{candidate: c, parents: m.parents()})
		} else {
			rawFacts[c.ID] = c
			matches = append(matches, match{candidate: c})
		}
	}

	candidates := []candidate{}
	seen := make(map[string]bool)
	add := func(c candidate) {
		if !seen[c.ID] {
			seen[c.ID] = true
			candidates = append(candidates, c)
		}
	}
	for _, m := range matches {
		// Consolidation can omit details. When all parents were also recalled,
		// keep their full text at the earliest position of each linked result.
		if len(m.parents) > 0 && !slices.ContainsFunc(m.parents, func(id string) bool {
			_, found := rawFacts[id]
			return !found
		}) {
			for _, id := range m.parents {
				add(rawFacts[id])
			}
			continue
		}
		add(m.candidate)
	}
	return candidates
}

// A project or topic filter may admit records via document tags. New
// observations have neither document nor topic tags. Include only exact
// observation tag sets of eligible documents, then verify every parent.
func (s bankState) observationFilter(a access, tags []string) any {
	leaf := map[string]any{"tags": tags, "match": "any_strict"}
	choices := []any{leaf}
	seen := map[string]bool{}
	for _, d := range s.Documents {
		if d.DocumentOnly || !d.SourceScoped || !a.allowsDocument(d) || d.Project != "" && slices.Contains(tags, projectTag(d.Project)) {
			continue
		}
		scopeTags := d.observationTags()
		key := strings.Join(scopeTags, "\x00")
		if !seen[key] {
			choices = append(choices, map[string]any{"tags": scopeTags, "match": "exact"})
			seen[key] = true
		}
	}
	if len(choices) == 1 {
		return leaf
	}
	return map[string]any{"or": choices}
}

func (e *engine) recall(ctx context.Context, p recallRequest) (recallResult, error) {
	result := recallResult{Candidates: []candidate{}}
	if err := p.access.validate(); err != nil {
		return result, err
	}
	if strings.TrimSpace(p.Query) == "" || len(p.Query) > 8192 || p.Limit < 1 || p.Limit > 500 || p.MaxTokens < 0 || p.MaxTokens > 8192 {
		return result, invalid("Recall requires a bounded query, result limit, and token budget.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.bankFor(p.partition)
	if err != nil {
		return result, err
	}
	b.state, err = b.loadState()
	if err != nil {
		return result, err
	}
	if !b.state.recallable(p.access) {
		result.Degraded = "bank_pending"
		return result, nil
	}
	if !b.state.Created {
		return result, nil
	}
	scopeTags, visibilityTags := []string{}, []string{}
	for _, s := range p.Scopes {
		scopeTags = append(scopeTags, s.tag())
	}
	for _, v := range p.Visibility {
		visibilityTags = append(visibilityTags, visibilityTag(v))
		switch v {
		case "shared":
			visibilityTags = append(visibilityTags, visibilityTag("shared_with_workers"))
		case "private":
			visibilityTags = append(visibilityTags, visibilityTag("assistant_only"), visibilityTag("owner_only"))
		}
	}
	if p.MaxTokens == 0 {
		p.MaxTokens = 4096
	}
	groups := []any{map[string]any{"tags": []string{managedTag}, "match": "all_strict"}}
	var excluded []string
	for id, d := range b.state.Documents {
		if d.Superseded {
			excluded = append(excluded, documentTag(id))
			// Private and shared summaries can have the same source.
			// Only a retired chat generation has an exclusive source tag.
			if d.SourceScoped && d.Epoch != "" {
				excluded = append(excluded, sourceTag(d.Source.ID, d.Epoch))
			}
		}
	}
	if len(excluded) > 0 {
		slices.Sort(excluded)
		groups = append(groups, map[string]any{"not": map[string]any{"tags": slices.Compact(excluded), "match": "any_strict"}})
	}
	if !p.allTopics {
		groups = append(groups, map[string]any{"tags": scopeTags, "match": "any_strict"})
	}
	groups = append(groups, map[string]any{"tags": visibilityTags, "match": "any_strict"})
	if len(p.projects) > 0 || p.globalOnly {
		tags := []string{}
		for _, project := range p.projects {
			tags = append(tags, projectTag(project))
		}
		// Global shares and pre-upgrade projects have no native project tag.
		for id, d := range b.state.Documents {
			if d.Project == "" && p.allowsDocument(d) {
				tags = append(tags, documentTag(id))
			}
		}
		if len(tags) == 0 {
			return result, nil
		}
		groups = append(groups, b.state.observationFilter(p.access, tags))
	}
	if p.topic != "" {
		tags := []string{topicTag(p.topic)}
		for id, d := range b.state.Documents {
			if d.Topic == "" && p.allowsDocument(d) {
				tags = append(tags, documentTag(id))
			}
		}
		groups = append(groups, b.state.observationFilter(p.access, tags))
	}
	cfg := e.currentConfig()
	prune := true
	if cfg.RecallRerankPrune != nil {
		prune = *cfg.RecallRerankPrune
	}
	var res recallResponse
	query := map[string]any{
		"query": p.Query, "budget": "mid", "max_tokens": p.MaxTokens,
		"rerank": map[string]bool{"prune": prune},
		"types":  []string{"world", "experience", "observation"},
		// The adapter folds only authorized parents and keeps their full text.
		"prefer_observations": false,
		// Hindsight rejects a flat tags filter alongside compound groups.
		"tag_groups": groups,
		"include":    map[string]any{"source_facts": map[string]int{"max_tokens": p.MaxTokens}},
	}
	if floor := cfg.RecallMinScore; floor != nil {
		query["min_scores"] = map[string]float64{"final": *floor}
	}
	if err := b.client.request(ctx, http.MethodPost, b.path+"/memories/recall", query, &res); err != nil || res.Results == nil {
		result.Degraded = "provider_unavailable"
		return result, nil
	}
	current, err := b.loadState()
	if err != nil {
		return result, err
	}
	if !current.recallable(p.access) {
		result.Degraded = "bank_pending"
		return result, nil
	}
	// A normal retain may commit while the provider recall is in flight. Use
	// the newest ledger so only its committed document records authorize the
	// provider response. Purge tombstones remain a hard fence.
	b.state = current
	result.Candidates = b.recallCandidates(p.access, res, strings.TrimSpace(p.Query))
	if len(result.Candidates) > p.Limit {
		result.Truncated = true
		result.Candidates = result.Candidates[:p.Limit]
	}
	return result, nil
}

type inspectRequest struct {
	access
	Kind           string `json:"kind"`
	ID             string `json:"id"`
	IncludeHistory bool   `json:"include_history,omitempty"`
}

type inspectResult struct {
	Memory   *candidate        `json:"memory,omitempty"`
	Document *providerDocument `json:"document,omitempty"`
	Source   *sourceRef        `json:"source,omitempty"`
	Model    *providerModel    `json:"mental_model,omitempty"`
	Revision uint64            `json:"revision,omitempty"`
	History  json.RawMessage   `json:"history,omitempty"`
}

func (e *engine) inspect(ctx context.Context, p inspectRequest) (inspectResult, error) {
	var out inspectResult
	if err := p.access.validate(); err != nil {
		return out, err
	}
	if !providerIDPattern.MatchString(p.ID) {
		return out, invalid("Invalid inspect ID.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, false)
	if err != nil {
		return out, err
	}
	defer b.close()
	if err := b.reconcileRetain(ctx, false); err != nil {
		return out, err
	}
	if err := b.readable(); err != nil {
		return out, err
	}
	if !b.state.Created {
		return out, errDenied
	}
	var historyPath string
	switch p.Kind {
	case "document":
		d, ok := b.state.Documents[p.ID]
		if !ok || d.Purged || !p.access.permits(d.Scope, d.Visibility) {
			return out, errDenied
		}
		if d.Uncommitted {
			// A failed write can leave partial data. Denying it would tell
			// the host that there is nothing to purge.
			return out, errConflict
		}
		doc, err := b.readDocument(ctx, d)
		if err != nil {
			return out, err
		}
		out.Document, out.Source, out.Revision = &doc, &d.Source, d.Source.Revision
		historyPath = "/documents/" + p.ID + "/history"
	case "memory":
		m, err := b.readMemory(ctx, p.ID)
		if err != nil {
			return out, err
		}
		facts := map[string]providerMemory{}
		for _, id := range m.parents() {
			fact, err := b.readMemory(ctx, id)
			if err != nil {
				return out, err
			}
			facts[id] = fact
		}
		c, ok := b.candidate(p.access, m, facts)
		if !ok {
			return out, errDenied
		}
		out.Memory = &c
	case "mental_model":
		m, ok := b.state.Models[p.ID]
		if !ok || !p.access.permits(m.Scope, m.Visibility) {
			return out, errDenied
		}
		if m.Generation != b.state.Generation {
			return out, errBusy
		}
		model, err := b.readModel(ctx, m)
		if err != nil {
			return out, err
		}
		if model.Stale {
			return out, errBusy
		}
		out.Model, out.Revision = &model, m.Revision
		historyPath = "/mental-models/" + p.ID + "/history"
	default:
		return out, invalid("Unknown inspect kind.")
	}
	if p.IncludeHistory && historyPath != "" {
		if err := b.client.request(ctx, http.MethodGet, b.path+historyPath, nil, &out.History); err != nil {
			return inspectResult{}, err
		}
	}
	return out, nil
}

type mutateRequest struct {
	access
	OperationID string `json:"operation_id"`
	ID          string `json:"id"`
	Expected    string `json:"expected_revision"`
	Action      string `json:"action"`
	Text        string `json:"text,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func (e *engine) mutate(ctx context.Context, p mutateRequest) (receipt, error) {
	if err := p.access.validate(); err != nil {
		return receipt{}, err
	}
	if !providerIDPattern.MatchString(p.ID) || p.Expected == "" || !validCoordinate(p.OperationID) || (p.Action != "edit" && p.Action != "invalidate") || (p.Action == "edit" && (strings.TrimSpace(p.Text) == "" || len(p.Text) > 4096)) || len(p.Reason) > 512 {
		return receipt{}, invalid("Mutate requires a fact, expected revision, operation ID, and edit or invalidate action.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, true)
	if err != nil {
		return receipt{}, err
	}
	defer b.close()
	key := p.OperationID
	p.OperationID = ""
	fingerprint := digest(p)
	if saved, ok := b.state.Receipts[key]; ok {
		if !p.access.permits(saved.Scope, saved.Visibility) || saved.Fingerprint != fingerprint {
			return receipt{}, errConflict
		}
		return saved.Result, nil
	}
	if b.state.Rebuild || !b.state.Created {
		return receipt{}, errBusy
	}
	if in := b.state.Intent; in != nil && (in.ID != key || in.Fingerprint != fingerprint) {
		return receipt{}, errBusy
	}
	m, err := b.readMemory(ctx, p.ID)
	if err != nil {
		return receipt{}, err
	}
	// On retry, an already invalidated fact still needs its ownership checked.
	check := m
	check.State = "valid"
	d, ok := b.factDocument(p.access, check)
	if !ok {
		return receipt{}, errDenied
	}
	alreadyApplied := (p.Action == "edit" && m.Text == p.Text && m.State != "invalidated") || (p.Action == "invalidate" && m.State == "invalidated")
	if b.state.Intent == nil {
		if m.State == "invalidated" || b.memoryRevision(m, []sourceRef{d.Source}) != p.Expected {
			return receipt{}, errConflict
		}
		if err := b.begin(&intent{Kind: "mutate", ID: key, Fingerprint: fingerprint, Scope: d.Scope, Visibility: d.Visibility, DocumentID: m.DocumentID}); err != nil {
			return receipt{}, err
		}
	} else if !alreadyApplied && b.memoryRevision(m, []sourceRef{d.Source}) != p.Expected {
		return b.pending("mutation_conflict"), nil
	}
	if !alreadyApplied {
		patch := map[string]string{"text": p.Text}
		if p.Action == "invalidate" {
			patch = map[string]string{"state": "invalidated", "reason": p.Reason}
		}
		if err := b.client.request(ctx, http.MethodPatch, b.path+"/memories/"+p.ID, patch, nil); err != nil {
			return b.pending("mutation"), nil
		}
		m, err = b.readMemory(ctx, p.ID)
		if err != nil || (p.Action == "edit" && (m.Text != p.Text || m.State == "invalidated")) || (p.Action == "invalidate" && m.State != "invalidated") {
			return b.pending("mutation_readback"), nil
		}
	}
	b.state.Generation++
	return b.finish(receipt{DocumentID: d.Source.documentID(), Revision: d.Source.Revision, Verified: []string{"mutation_readback"}})
}

// entriesInteractiveTimeout bounds one interactive memory.entries read on the
// adapter side. The host applies its own scene deadline (2s for automatic
// recall), so this ceiling stays above it and never cuts a read short. Measured Hindsight embedding itself is fast
// (~70ms); a CPU cross-encoder rerank can dominate and is governed by the
// service/bank configuration, not this deadline.
const entriesInteractiveTimeout = 2500 * time.Millisecond

// entriesEnvelope is the published memory.entries params plus the host's
// opt-in v2 contract fields. They ride the same RPC and stay private to the
// trusted host experiment; older hosts never send them.
type entriesEnvelope struct {
	Project    string   `json:"project,omitempty"`
	Visibility audience `json:"visibility,omitempty"`
	Scope      audience `json:"scope,omitempty"`
	Topic      string   `json:"topic,omitempty"`
	SpaceID    string   `json:"space_id,omitempty"`
	wire.MemoryEntriesParams
	ContractVersion      int    `json:"contract_version,omitempty"`
	DatasetID            string `json:"dataset_id,omitempty"`
	IncludeAssistantOnly bool   `json:"include_assistant_only,omitempty"`
}

type entryLabels struct {
	Space      string `json:"space"`
	Project    string `json:"project,omitempty"`
	Visibility string `json:"visibility"`
}

type entriesAnswer struct {
	labels []entryLabels
	wire.MemoryEntriesResult
	ContractVersion int    `json:"contract_version,omitempty"`
	DatasetID       string `json:"dataset_id,omitempty"`
}

// Add private v2 labels without changing the published v1 SDK shape.
func (a entriesAnswer) MarshalJSON() ([]byte, error) {
	type plain entriesAnswer
	if a.labels == nil {
		return json.Marshal(plain(a))
	}
	type labeled struct {
		wire.MemoryEntry
		entryLabels
	}
	entries := make([]labeled, len(a.Entries))
	for i, e := range a.Entries {
		entries[i] = labeled{e, a.labels[i]}
	}
	return json.Marshal(struct {
		plain
		Entries []labeled `json:"entries"`
	}{plain(a), entries})
}

// entries keeps the v1 entry point used by the live integration test and
// direct callers; the RPC handler goes through answerEntries with the envelope.
func (e *engine) entries(ctx context.Context, p wire.MemoryEntriesParams) (wire.MemoryEntriesResult, error) {
	answer, err := e.answerEntries(ctx, entriesEnvelope{MemoryEntriesParams: p})
	return answer.MemoryEntriesResult, err
}

// Legacy v1 requests have no task or actor grant. Explicit project coordinates
// always narrow the read. A query-bearing request addressed to the main space
// may additionally read the owner's global/main shared pool, which is the
// authoritative home of standing rules and imported general memories. Every
// result still has to pass the same strict scope/visibility lineage checks.
func (e *engine) answerEntries(ctx context.Context, env entriesEnvelope) (entriesAnswer, error) {
	p := env.MemoryEntriesParams
	out := entriesAnswer{MemoryEntriesResult: wire.MemoryEntriesResult{Entries: []wire.MemoryEntry{}, Tagged: true}}
	if p.Contribution != contributionID || p.Limit < 1 || p.Limit > 500 || len(p.After) > 512 {
		return out, invalid("Invalid memory.entries request.")
	}
	cfg := e.currentConfig()
	if !cfg.Enabled {
		return out, errNotReady
	}
	if env.ContractVersion != 0 && env.ContractVersion != 2 {
		return out, invalid("Unsupported memory.entries contract version.")
	}
	v2 := env.ContractVersion == 2
	// The private v2 engine grant carries the configured dataset. A mismatch is
	// an out-of-scope read and must never downgrade to the broader path.
	if v2 && env.DatasetID != cfg.DatasetID {
		return out, errDenied
	}
	// An empty page still belongs to the negotiated dataset. The host treats
	// a missing acknowledgement as a legacy response.
	if v2 {
		out.ContractVersion, out.DatasetID = 2, cfg.DatasetID
	}
	if p.Domain != "" && p.Domain != "work" && p.Domain != "general" {
		return out, nil
	}
	for _, layer := range p.Layers {
		if !validEntryLayer(layer) {
			return out, nil
		}
	}
	a, err := e.entriesAccess(env)
	if err != nil {
		return out, err
	}
	spaceID := a.SpaceID
	query := strings.TrimSpace(p.Query)
	// A semantic entries page always needs a query. The host's unfiltered pool
	// refresh sends no query and stays empty; it must not become a broad
	// semantic page.
	if query == "" {
		return out, nil
	}
	// The adapter projects facts only; an explicit non-fact layer cannot be
	// answered from these records.
	if len(p.Layers) > 0 && !slices.Contains(p.Layers, "fact") {
		return out, nil
	}
	if len(a.Scopes) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, entriesInteractiveTimeout)
	defer cancel()
	res, err := e.recall(ctx, recallRequest{access: a, Query: p.Query, Limit: 500})
	if err != nil {
		return out, err
	}
	if res.Degraded != "" {
		return out, &ext.Error{Code: "not_ready", Message: "Hindsight recall is temporarily unavailable."}
	}
	entries := []wire.MemoryEntry{}
	var labels []entryLabels
	for i, c := range res.Candidates {
		// A legacy host can only recheck a single source and cannot
		// distinguish a synthesis from a fact.
		observation := c.Kind == "entity_state"
		if (observation && !v2) || len(c.Sources) == 0 || utf8.RuneCountInString(c.Text) > 4096 || len(c.Categories) > 8 {
			continue
		}

		origin := spaceID
		if origin == "main" {
			origin = ""
		}
		entry := wire.MemoryEntry{Topic: c.Topic, ID: "hs-" + digest([]any{a.partition, c.ID}), Text: c.Text, Status: "active", OriginSpace: origin, Categories: c.Categories, Layer: "fact", Domain: "work", Rank: 1000 - i, SourceRef: c.Sources[0].ID}
		if _, err := time.Parse(time.RFC3339Nano, c.Mentioned); err == nil {
			entry.UpdatedAt = c.Mentioned
		}
		if observation {
			entry.Observation = true
			for _, source := range c.Sources {
				if !slices.Contains(entry.SourceRefs, source.ID) {
					entry.SourceRefs = append(entry.SourceRefs, source.ID)
				}
			}
		}
		if c.Project != "" {
			// Project facts keep their explicit applicability line and subject.
			entry.Where = &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: wire.MemoryPlaceID(c.Project)}}}
			if utf8.RuneCountInString(c.Project) <= 80 {
				entry.Subjects = []string{c.Project}
			}
		}
		entries = append(entries, entry)
		if v2 {
			labels = append(labels, entryLabels{spaceID, c.Project, canonicalVisibility(c.Visibility)})
		}
	}
	start := 0
	fingerprint := digest([]any{env.ContractVersion, env.DatasetID, env.Scope, env.Project, env.Visibility, env.Topic, spaceID, a.Visibility, a.Scopes, p.Query, p.Domain, p.Layers, entries, labels})
	if p.After != "" {
		version, offset, ok := strings.Cut(p.After, ":")
		n, err := strconv.Atoi(offset)
		if !ok || err != nil || version != fingerprint || n < 1 || n >= len(entries) {
			return out, invalid("Memory cursor is invalid or stale.")
		}
		start = n
	}
	// Bound even a page of large UTF-8 entries below the v1 one-megabyte limit.
	end := min(start+p.Limit, len(entries), start+40)
	out.Entries = entries[start:end]
	if v2 {
		out.labels = labels[start:end]
	}
	if end < len(entries) {
		out.HasMore, out.After = true, fingerprint+":"+strconv.Itoa(end)
	}
	return out, nil
}

func listQuery(limit, offset int) url.Values {
	return url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
}

// validEntryLayer matches the host's published MemoryEntry layer vocabulary.
// The adapter currently projects only fact records; unknown layers yield no
// entries rather than being silently mislabeled.
func validEntryLayer(layer string) bool {
	switch layer {
	case "interaction_rule", "domain_principle", "stance", "portrait", "fact":
		return true
	}
	return false
}

// entriesAccess derives the grant once for both v2 read methods.
func (e *engine) entriesAccess(env entriesEnvelope) (access, error) {
	p := env.MemoryEntriesParams
	v2 := env.ContractVersion == 2
	spaceID := p.Space
	if env.SpaceID != "" {
		if spaceID != "" && spaceID != env.SpaceID {
			return access{}, errDenied
		}
		spaceID = env.SpaceID
	}
	if env.Topic != "" && !validCoordinate(env.Topic) {
		return access{}, errDenied
	}
	if env.Scope != "" {
		if !v2 {
			return access{}, errDenied
		}
		var err error
		spaceID, err = scopeSpace(string(env.Scope), spaceID)
		if err != nil {
			return access{}, err
		}
	}
	if spaceID == "" {
		spaceID = "main"
	}
	if !spacePattern.MatchString(spaceID) {
		return access{}, invalid("Invalid memory space.")
	}
	mainSpaceGranted := spaceID == "main"
	a := access{partition: e.configuredPartition(spaceID), Visibility: []string{"shared"}, topic: env.Topic}
	a.separate = env.Project != "" || env.Visibility != ""
	if a.separate && !v2 {
		return access{}, errDenied
	}
	if env.Project != "" {
		if !validCoordinate(env.Project) || len(p.Projects) > 0 && !slices.Contains(p.Projects, env.Project) {
			return access{}, errDenied
		}
		p.Projects = []string{env.Project}
	}
	owner := env.Scope == "owner" || env.Scope == "" && v2 && mainSpaceGranted && env.IncludeAssistantOnly
	if env.Visibility != "" {
		switch canonicalVisibility(string(env.Visibility)) {
		case "shared":
			owner = false
		case "private":
			if env.Scope != "" && env.Scope != "owner" || strings.HasPrefix(spaceID, "guest-") {
				return access{}, errDenied
			}
			owner = true
		default:
			return access{}, errDenied
		}
	}
	if owner {
		a.Visibility = []string{"shared", "private"}
		if !a.separate && env.Scope == "" {
			// The legacy assistant flag did not grant owner-only records.
			a.Visibility = []string{"shared", "assistant_only"}
		}
	}
	if a.separate {
		a.projects = p.Projects
		a.globalOnly = !owner && len(a.projects) == 0
		a.allTopics = owner && len(a.projects) == 0
	} else if env.Scope != "" {
		a.allTopics = len(p.Projects) == 0 && env.Topic == ""
		if env.Topic != "" {
			if len(p.Projects) > 0 && !slices.Contains(p.Projects, env.Topic) {
				return access{}, errDenied
			}
			a.Scopes = append(a.Scopes, scope{"project", env.Topic}, scope{"direction", env.Topic})
		}
	}
	if mainSpaceGranted || env.Scope != "" || a.separate {
		a.Scopes = append(a.Scopes, scope{"global", "main"})
	}
	seenProjects := map[string]bool{}
	for _, project := range p.Projects {
		sc := scope{"project", project}
		if !sc.valid() {
			return access{}, invalid("Invalid project coordinate.")
		}
		if seenProjects[project] || !a.separate && env.Scope != "" && env.Topic != "" {
			continue
		}
		seenProjects[project] = true
		a.Scopes = append(a.Scopes, sc)
	}

	return a, nil
}

func (e *engine) recallRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	cfg := e.currentConfig()
	var header struct {
		Visibility json.RawMessage `json:"visibility"`
		OwnerID    string          `json:"owner_id"`
		MaxTokens  int             `json:"max_tokens"`
	}
	if json.Unmarshal(raw, &header) != nil || header.OwnerID != cfg.OwnerID {
		return nil, errDenied
	}
	if len(header.Visibility) > 0 && header.Visibility[0] == '[' {
		// Older lifecycle callers supply explicit arrays of scopes and grants.
		var legacy struct {
			recallRequest
			Space   string `json:"space"`
			Project string `json:"project"`
			Topic   string `json:"topic"`
		}
		if json.Unmarshal(raw, &legacy) != nil {
			return nil, errDenied
		}
		if legacy.Space != "" {
			if legacy.SpaceID != "" && legacy.SpaceID != legacy.Space {
				return nil, errDenied
			}
			legacy.SpaceID = legacy.Space
		}
		if legacy.SpaceID == "" {
			legacy.SpaceID = "main"
		}
		if legacy.Project != "" {
			if !validCoordinate(legacy.Project) {
				return nil, errDenied
			}
			legacy.projects = []string{legacy.Project}
		}
		legacy.topic = legacy.Topic
		legacy.separate = legacy.Project != "" || legacy.Topic != ""
		return e.recall(ctx, legacy.recallRequest)
	}
	var env entriesEnvelope
	if json.Unmarshal(raw, &env) != nil || env.DatasetID != cfg.DatasetID || env.Visibility == "" {
		return nil, errDenied
	}
	a, err := e.entriesAccess(env)
	if err != nil {
		return nil, err
	}
	result, err := e.recall(ctx, recallRequest{access: a, Query: env.Query, Limit: env.Limit, MaxTokens: header.MaxTokens})
	for i := range result.Candidates {
		c := &result.Candidates[i]
		c.Visibility = canonicalVisibility(c.Visibility)
		c.Space = a.SpaceID
	}
	return result, err
}
