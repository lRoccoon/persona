package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type retainRequest struct {
	Epoch         string   `json:"epoch,omitempty"`
	EpochSegments []string `json:"epoch_segments,omitempty"`
	fromRPC       bool
	legacyProject string
	Project       string `json:"project,omitempty"`
	Topic         string `json:"topic,omitempty"`
	Async         bool   `json:"async,omitempty"`
	partition
	OperationID string    `json:"operation_id"`
	Source      sourceRef `json:"source"`
	Scope       scope     `json:"scope"`
	Visibility  string    `json:"visibility"`
	Categories  []string  `json:"categories"`
	Content     string    `json:"content"`
	Context     string    `json:"context,omitempty"`
	Timestamp   string    `json:"timestamp,omitempty"`
}

var categoryPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func (p retainRequest) validate() error {
	if (p.Project != "" && !validCoordinate(p.Project)) || (p.Topic != "" && !validCoordinate(p.Topic)) || !p.Source.valid() || !p.Scope.valid() || !validVisibility(p.Visibility) || len(p.Categories) > 8 || strings.TrimSpace(p.Content) == "" || len(p.Content) > 1<<20 || len(p.Context) > 4096 {
		return invalid("Retain requires a versioned source, explicit scope, visibility, categories, and bounded content.")
	}
	if p.Epoch != "" && (!validCoordinate(p.Epoch) || p.Source.Segment == "") {
		return invalid("Invalid source epoch.")
	}
	if len(p.EpochSegments) > 0 && (p.Epoch == "" || slices.ContainsFunc(p.EpochSegments, func(segment string) bool { return !validCoordinate(segment) })) {
		return invalid("Invalid source epoch or snapshot.")
	}
	// A nil category list means the caller did not classify the source.
	if p.Categories == nil {
		return errDenied
	}
	for _, category := range p.Categories {
		if !categoryPattern.MatchString(category) {
			return invalid("Invalid memory category.")
		}
	}
	if p.Timestamp != "" && p.Timestamp != "unset" {
		if _, err := time.Parse(time.RFC3339Nano, p.Timestamp); err != nil {
			return invalid("Invalid source timestamp.")
		}
	}
	return nil
}

type providerDocument struct {
	ID           string            `json:"id"`
	BankID       string            `json:"bank_id"`
	OriginalText string            `json:"original_text"`
	ContentHash  string            `json:"content_hash"`
	Tags         []string          `json:"tags"`
	Metadata     map[string]string `json:"document_metadata"`
	UnitCount    int               `json:"memory_unit_count"`
}

func (d documentRecord) metadata() map[string]string {
	return map[string]string{
		"persona_source_revision": strconv.FormatUint(d.Source.Revision, 10),
		"persona_digest":          d.Digest,
	}
}

func (d documentRecord) matchesMetadata(m map[string]string) bool {
	return m["persona_source_revision"] == strconv.FormatUint(d.Source.Revision, 10) && m["persona_digest"] == d.Digest
}

func (b *bank) readDocument(ctx context.Context, d documentRecord) (providerDocument, error) {
	var doc providerDocument
	err := b.client.request(ctx, http.MethodGet, b.path+"/documents/"+d.Source.documentID(), nil, &doc)
	if missing(err) || err == nil && (doc.ID != d.Source.documentID() || doc.BankID != b.id || doc.ContentHash != d.ContentHash || !d.matchesMetadata(doc.Metadata) || !hasTags(doc.Tags, d.tags())) {
		err = errConflict
	}
	return doc, err
}

func (b *bank) ensureCreated(ctx context.Context) error {
	if b.state.Created {
		return nil
	}
	if !b.state.Creating {
		// A bank without its ledger cannot be opened as a fresh writer.
		// This also protects a previous installation's source revisions.
		ids, err := b.client.bankIDs(ctx)
		if err != nil {
			return err
		}
		if slices.Contains(ids, b.id) {
			if err := b.update(ctx, func() error {
				b.state.Rebuild = true
				return b.save()
			}); err != nil {
				return err
			}
			return errConflict
		}
		if err := b.update(ctx, func() error {
			if b.state.Created || b.state.Creating {
				return nil
			}
			b.state.Creating = true
			return b.save()
		}); err != nil {
			return err
		}
	}
	var result struct {
		BankID string `json:"bank_id"`
	}
	if err := b.client.request(ctx, http.MethodPut, b.path, map[string]any{"name": b.id, "enable_observations": true}, &result); err != nil {
		return err
	}
	if result.BankID != b.id {
		return errConflict
	}
	return b.update(ctx, func() error {
		b.state.Created = true
		b.state.Creating = false
		return b.save()
	})
}

// An authenticated remember update may move its existing document between
// projects. The source, segment, visibility and classification stay fixed.
// Shared references are content-addressed and must keep their original body.
func (d documentRecord) canRelink(next documentRecord) bool {
	if next.Source.Revision <= d.Source.Revision || d.projectID() == next.projectID() {
		return false
	}
	global := scope{"global", "main"}
	if strings.HasPrefix(next.Source.ID, "remember-") && next.Visibility == "private" {
		return d.Scope == global && next.Scope == global
	}
	if !strings.HasPrefix(next.Source.ID, "shared:") || next.Visibility != "shared" || d.ContentHash != next.ContentHash {
		return false
	}
	valid := func(r documentRecord) bool {
		if r.projectID() == "" {
			return r.Scope == global
		}
		return r.Scope == (scope{"project", r.projectID()})
	}
	return valid(d) && valid(next)
}

// The open bank already fixes owner, space and dataset. Older hosts omitted
// context or encoded visibility differently. Never rewrite the original
// provider tags or digest when acknowledging an already committed revision.
func (d documentRecord) equivalentRevision(next documentRecord) bool {
	return d.committed() && d.Source == next.Source && d.ContentHash == next.ContentHash &&
		d.Scope == next.Scope && d.projectID() == next.projectID() && d.Topic == next.Topic &&
		canonicalVisibility(d.Visibility) == canonicalVisibility(next.Visibility) && slices.Equal(d.Categories, next.Categories)
}

func (e *engine) retain(ctx context.Context, p retainRequest) (receipt, error) {
	if err := p.validate(); err != nil {
		return receipt{}, err
	}
	if !validCoordinate(p.OperationID) {
		return receipt{}, invalid("An operation ID is required.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, true)
	if err != nil {
		return receipt{}, err
	}
	defer b.close()
	id := p.Source.documentID()
	key := p.OperationID
	p.OperationID = ""
	async := p.Async
	p.Async = false
	if p.fromRPC {
		// An older host omitted snapshot fields. Preserve its in-flight
		// fingerprint when the same operation is retried after an upgrade.
		if p.Epoch != "" {
			legacy := p
			legacy.Epoch, legacy.EpochSegments = "", nil
			legacy = b.normalizeRetain(legacy, key, id)
			fp := digest(legacy)
			if b.state.Receipts[key].Fingerprint == fp || b.state.Intent != nil && b.state.Intent.ID == key && b.state.Intent.Fingerprint == fp {
				p = legacy
			}
		}
		p = b.normalizeRetain(p, key, id)
	}
	fingerprint := digest(p)
	if saved, ok := b.state.Receipts[key]; ok && saved.Result.Status == "failed" {
		if saved.Fingerprint != fingerprint || saved.Scope != p.Scope || saved.Visibility != p.Visibility {
			return receipt{}, errConflict
		}
		delete(b.state.Receipts, key)
	}
	if saved, ok := b.state.Receipts[key]; ok && saved.Result.Status == "submitted" {
		if saved.Fingerprint != fingerprint || saved.Scope != p.Scope || saved.Visibility != p.Visibility {
			return receipt{}, errConflict
		}
		return b.pollSubmission(ctx, saved)
	}
	for _, other := range b.state.Receipts {
		if other.Result.Status == "submitted" && other.Result.DocumentID == id {
			return receipt{}, errBusy
		}
	}
	if in := b.state.Intent; in != nil {
		if in.Kind != "retain" {
			return receipt{}, errBusy
		}
		retry := in.ID == key && in.Fingerprint == fingerprint
		b.release()
		retryable, err := b.reconcileRetainUnlocked(ctx, retry)
		if err != nil {
			return receipt{}, err
		}
		if b.state.Intent != nil {
			if retry && retryable {
				if err := b.acquire(ctx); err != nil {
					return receipt{}, err
				}
			} else if retry {
				return b.pending("retain_operation"), nil
			} else {
				return receipt{}, errBusy
			}
		}
		if b.lock == nil {
			if err := b.acquire(ctx); err != nil {
				return receipt{}, err
			}
		}
	}
	d := documentRecord{DocumentOnly: b.client.documentOnly, SourceScoped: true, Epoch: p.Epoch, Project: p.Project, Topic: p.Topic, Source: p.Source, Scope: p.Scope, Visibility: p.Visibility, Categories: p.Categories, Digest: fingerprint, ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte(p.Content)))}
	old, exists := b.state.Documents[id]
	if exists && p.fromRPC && old.Digest != fingerprint && old.equivalentRevision(d) {
		// Use the original identity even for a new operation key. A key bound
		// to another operation still fails the normal receipt check below.
		fingerprint = old.Digest
		d = old
		p.Visibility = old.Visibility
	}
	moved := old.Scope != p.Scope || old.projectID() != d.projectID()
	if exists && (old.Purged || old.Source.Revision > p.Source.Revision ||
		canonicalVisibility(old.Visibility) != canonicalVisibility(p.Visibility) || !slices.Equal(old.Categories, p.Categories) ||
		moved && !(p.fromRPC && old.canRelink(d)) ||
		old.Source.Revision == p.Source.Revision && old.Digest != fingerprint) {
		return receipt{}, errConflict
	}
	if r, replay, err := b.previous(key, fingerprint, p.Scope, p.Visibility); replay || err != nil {
		return r, err
	}
	// A segment belongs to one generation. A retry may return its old
	// receipt above, but a new operation cannot erase its retirement fence.
	if (old.Epoch != "" && (old.Superseded || old.Epoch != d.Epoch)) || b.state.retiredEpoch(d) {
		return receipt{}, errConflict
	}
	if b.state.Intent == nil {
		d.Operations = old.Operations
		b.state.noteSnapshot(d, p.EpochSegments)
		if err := b.begin(&intent{Kind: "retain", ID: key, Fingerprint: fingerprint, Scope: p.Scope, Visibility: p.Visibility, DocumentID: id, Document: &d, ProviderID: operationUUID(rand.Text())}); err != nil {
			return receipt{}, err
		}
	}
	if exists && old.committed() && old.Source.Revision == d.Source.Revision {
		// Replay with a different host operation ID still consumes no new work.
		return b.finish(receipt{DocumentID: id, Revision: d.Source.Revision, Verified: []string{"revision_already_applied"}})
	}
	b.release()
	if err := b.ensureCreated(ctx); err != nil {
		return b.pending("bank_create"), nil
	}
	// Revalidate the persisted intent under the ledger lock and keep the lock
	// across the submission. A concurrent purge or reconcile must not abandon
	// the intent while the provider write is in flight and then let the late
	// request recreate a deleted document.
	if err := b.acquire(ctx); err != nil {
		return receipt{}, err
	}
	if r, replay, err := b.previous(key, fingerprint, p.Scope, p.Visibility); replay || err != nil {
		b.release()
		return r, err
	}
	in := b.state.Intent
	if in == nil || in.Kind != "retain" {
		b.release()
		return receipt{}, errBusy
	}
	if in.Document == nil || in.DocumentID != id || in.ProviderID == "" {
		b.release()
		return receipt{}, stateError()
	}
	if !in.Submitting {
		in.Submitting = true
		if err := b.save(); err != nil {
			b.release()
			return receipt{}, err
		}
	}
	d = *in.Document
	item := map[string]any{"content": p.Content, "document_id": id, "update_mode": "replace", "metadata": d.metadata(), "tags": d.tags(), "observation_scopes": [][]string{d.observationTags()}}
	if p.Context != "" {
		item["context"] = p.Context
	}
	if p.Timestamp == "" {
		item["timestamp"] = "unset"
	} else {
		item["timestamp"] = p.Timestamp
	}
	var submitted struct {
		Success      bool     `json:"success"`
		BankID       string   `json:"bank_id"`
		OperationID  string   `json:"operation_id"`
		OperationIDs []string `json:"operation_ids"`
	}
	// Persist one UUID per attempt so a lost acknowledgement can be retried
	// idempotently and a confirmed failure can be submitted as new work.
	err = b.client.request(ctx, http.MethodPost, b.path+"/memories", map[string]any{"items": []any{item}, "async": true, "operation_id": in.ProviderID}, &submitted)
	b.release()
	if err != nil || !submitted.Success || submitted.BankID != b.id || submitted.OperationID != in.ProviderID || len(submitted.OperationIDs) > 1 {
		return b.pending("retain_submission"), nil
	}
	if async {
		return b.saveSubmission(ctx, in)
	}
	op, err := b.client.waitOperation(ctx, b.path, in.ProviderID)
	if err != nil {
		return b.pending("retain_operation"), nil
	}
	return b.finishRetain(ctx, op)
}

// Reconcile without the ledger lock. An unresolved retain remains a writer
// fence, while normal readers can continue from the committed ledger state.
func (b *bank) reconcileRetainUnlocked(ctx context.Context, retry bool) (bool, error) {
	in := b.state.Intent
	if in == nil || in.Kind != "retain" || b.state.Rebuild {
		return false, nil
	}
	if !b.state.Created {
		// The ledger must record bank creation before a retain can be submitted.
		if !retry {
			return false, b.abandonRetainPersist(ctx, in, providerOperation{})
		}
		return true, nil
	}
	op, err := b.client.operationStatus(ctx, b.path, in.ProviderID)
	switch {
	case missing(err) || err == nil && op.Status == "not_found":
		if !retry {
			return false, b.abandonRetainPersist(ctx, in, providerOperation{})
		}
		return true, nil
	case err == nil && op.Status == "failed":
		return false, b.abandonRetainPersist(ctx, in, op)
	case err == nil && op.Status == "completed":
		_, err := b.finishRetain(ctx, op)
		return false, err
	}
	// Cancellation is cooperative in Hindsight. The worker may still be writing.
	return false, nil
}

// Some legacy write paths enter reconciliation with the ledger lock held.
// Release it around provider I/O and reacquire it before returning.
func (b *bank) reconcileRetain(ctx context.Context, retry bool) error {
	wasLocked := b.lock != nil
	if wasLocked {
		b.release()
	}
	_, err := b.reconcileRetainUnlocked(ctx, retry)
	if wasLocked {
		if acquireErr := b.acquire(ctx); err == nil {
			err = acquireErr
		}
	}
	return err
}

func (b *bank) abandonRetainPersist(ctx context.Context, expected *intent, op providerOperation) error {
	return b.update(ctx, func() error {
		current := b.state.Intent
		if current == nil {
			return nil
		}
		if current.Kind != "retain" || current.ID != expected.ID || current.ProviderID != expected.ProviderID {
			return errBusy
		}
		return b.abandonRetain(op)
	})
}

func (b *bank) abandonRetain(op providerOperation) error {
	in := b.state.Intent
	if in.Document == nil || in.DocumentID != in.Document.Source.documentID() {
		return stateError()
	}
	// A failed job can leave partial data. Keep its lineage for purge and
	// keep authorizing recall with the last verified document, if any.
	d, ok := b.state.Documents[in.DocumentID]
	if !ok {
		d = *in.Document
		d.Uncommitted = true
	}
	if op.ID != "" {
		d.Operations = appendOperations(d.Operations, op)
	}
	b.state.Documents[in.DocumentID] = d
	b.state.Intent = nil
	b.state.Generation++
	if err := b.save(); err != nil {
		return err
	}
	if b.changed != nil {
		b.changed("retain_abandoned")
	}
	return nil
}

func (b *bank) finishRetain(ctx context.Context, op providerOperation) (receipt, error) {
	in := b.state.Intent
	if in.Document == nil || in.DocumentID != in.Document.Source.documentID() {
		return receipt{}, stateError()
	}
	d := *in.Document
	if _, err := b.readDocument(ctx, d); err != nil {
		return b.pending("document_readback"), nil
	}
	var result receipt
	err := b.update(ctx, func() error {
		current := b.state.Intent
		if current == nil {
			if saved, ok := b.state.Receipts[in.ID]; ok && saved.Result.ProviderOperation == op.ID {
				result = saved.Result
				return nil
			}
			return errBusy
		}
		if current.Kind != "retain" || current.Document == nil || current.DocumentID != in.DocumentID || current.ProviderID != in.ProviderID {
			return errBusy
		}
		d := *current.Document
		d.Operations = appendOperations(d.Operations, op)
		b.state.Documents[current.DocumentID] = d
		b.state.Generation++
		var err error
		result, err = b.finish(receipt{DocumentID: current.DocumentID, Revision: d.Source.Revision, ProviderOperation: op.ID, Verified: []string{"operation_completed", "document_readback"}})
		return err
	})
	return result, err
}

func appendOperations(previous []string, op providerOperation) []string {
	ids := slices.Clone(previous)
	if !slices.Contains(ids, op.ID) {
		ids = append(ids, op.ID)
	}
	for _, child := range op.Child {
		if providerIDPattern.MatchString(child.ID) {
			ids = append(ids, child.ID)
		}
	}
	return ids
}

type reflectRequest struct {
	partition
	OperationID string `json:"operation_id"`
	ModelID     string `json:"model_id"`
	Scope       scope  `json:"scope"`
	Visibility  string `json:"visibility"`
	Revision    uint64 `json:"revision"`
	Expected    uint64 `json:"expected_revision"`
	Name        string `json:"name"`
	Query       string `json:"query"`
}

type providerModel struct {
	ID        string   `json:"id"`
	BankID    string   `json:"bank_id"`
	Name      string   `json:"name"`
	Query     string   `json:"source_query"`
	Content   string   `json:"content"`
	Tags      []string `json:"tags"`
	Stale     bool     `json:"is_stale"`
	Refreshed string   `json:"last_refreshed_at"`
}

func (m modelRecord) tags() []string {
	return []string{managedTag, m.Scope.tag(), visibilityTag(m.Visibility)}
}

func (b *bank) readModel(ctx context.Context, m modelRecord) (providerModel, error) {
	var model providerModel
	err := b.client.request(ctx, http.MethodGet, b.path+"/mental-models/"+m.ID, nil, &model)
	if err == nil && (model.ID != m.ID || model.BankID != b.id || !hasTags(model.Tags, m.tags()) || model.Refreshed == "") {
		err = errConflict
	}
	return model, err
}

func (e *engine) reflect(ctx context.Context, p reflectRequest) (receipt, error) {
	if !validCoordinate(p.ModelID) || !p.Scope.valid() || !validVisibility(p.Visibility) || p.Revision == 0 || p.Revision <= p.Expected || strings.TrimSpace(p.Query) == "" || len(p.Query) > 4096 || strings.TrimSpace(p.Name) == "" || len(p.Name) > 256 {
		return receipt{}, invalid("Reflect requires a model, query, scope, visibility, and expected revision.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, true)
	if err != nil {
		return receipt{}, err
	}
	defer b.close()
	id := "model-" + digest(p.ModelID)
	key := p.OperationID
	p.OperationID = ""
	fingerprint := digest(p)
	if r, replay, err := b.previous(key, fingerprint, p.Scope, p.Visibility); replay || err != nil {
		return r, err
	}
	old, exists := b.state.Models[id]
	definition := digest([]string{p.Name, p.Query})
	if old.Revision != p.Expected || (exists && (old.Scope != p.Scope || old.Visibility != p.Visibility || old.Digest != definition)) {
		return receipt{}, errConflict
	}
	hasSource := false
	for _, doc := range b.state.Documents {
		if doc.committed() && doc.Scope == p.Scope && doc.Visibility == p.Visibility {
			hasSource = true
			break
		}
	}
	if !hasSource || !b.state.Created {
		return receipt{}, errDenied
	}
	m := modelRecord{ID: id, Scope: p.Scope, Visibility: p.Visibility, Revision: p.Revision, Digest: definition, Generation: b.state.Generation, Operations: old.Operations}
	if b.state.Intent == nil {
		if err := b.begin(&intent{Kind: "reflect", ID: key, Fingerprint: fingerprint, Scope: p.Scope, Visibility: p.Visibility, Model: &m}); err != nil {
			return receipt{}, err
		}
	}
	in := b.state.Intent
	if !in.Submitting {
		// Let prior extraction and consolidation finish before the model
		// captures its source watermark.
		if err := b.drain(ctx); err != nil {
			return b.pending("drain_operations"), nil
		}
		in.Submitting = true
		if err := b.save(); err != nil {
			return receipt{}, err
		}
		var response struct {
			OperationID string `json:"operation_id"`
		}
		if exists {
			err = b.client.request(ctx, http.MethodPost, b.path+"/mental-models/"+id+"/refresh", map[string]string{"mode": "full"}, &response)
		} else {
			err = b.client.request(ctx, http.MethodPost, b.path+"/mental-models", map[string]any{"id": id, "name": p.Name, "source_query": p.Query, "tags": m.tags(), "max_tokens": 512, "trigger": map[string]any{"tags_match": "all_strict", "mode": "full", "budget": "low", "fact_types": []string{"world", "experience"}, "exclude_mental_models": true, "refresh_after_consolidation": false}}, &response)
		}
		if err != nil || !providerIDPattern.MatchString(response.OperationID) {
			// Create/refresh has no client operation ID. Do not repeat an
			// ambiguous submission, which could race a later edit or purge.
			b.state.Rebuild = true
			if err := b.save(); err != nil {
				return receipt{}, err
			}
			return b.pending("unconfirmed_model_submission"), nil
		}
		b.state.Intent.ProviderID = response.OperationID
		if err := b.save(); err != nil {
			return receipt{}, err
		}
	}
	if in.ProviderID == "" {
		b.state.Rebuild = true
		if err := b.save(); err != nil {
			return receipt{}, err
		}
		return b.pending("unconfirmed_model_submission"), nil
	}
	op, err := b.client.waitOperation(ctx, b.path, in.ProviderID)
	if err != nil {
		return b.pending("model_operation"), nil
	}
	model, err := b.readModel(ctx, m)
	if err != nil || model.Name != p.Name || model.Query != p.Query {
		return b.pending("model_readback"), nil
	}
	m.Operations = appendOperations(old.Operations, op)
	b.state.Models[id] = m
	return b.finish(receipt{ModelID: id, Revision: m.Revision, ProviderOperation: in.ProviderID, Verified: []string{"operation_completed", "model_readback"}})
}
