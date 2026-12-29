package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
)

const managedTag = "persona-managed"
const maxLedgerBytes = 16 << 20

var errNotRegular = errors.New("ledger path is not a regular file")

type partition struct {
	OwnerID   string `json:"owner_id"`
	SpaceID   string `json:"space_id"`
	DatasetID string `json:"dataset_id"`
}

type scope struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func validCoordinate(id string) bool {
	return id != "" && id == strings.TrimSpace(id) && len(id) <= 128 && !strings.ContainsFunc(id, unicode.IsControl)
}

func (s scope) valid() bool {
	switch s.Kind {
	case "global", "direction", "project", "task", "personal":
		return validCoordinate(s.ID)
	}
	return false
}

func (s scope) tag() string { return "persona-scope:" + digest(s) }

func validVisibility(v string) bool {
	return canonicalVisibility(v) != ""
}

func canonicalVisibility(v string) string {
	switch v {
	case "private", "assistant_only", "owner_only":
		return "private"
	case "shared", "shared_with_workers":
		return "shared"
	}
	return ""
}

type access struct {
	projects   []string
	separate   bool
	globalOnly bool
	topic      string
	allTopics  bool
	partition
	Scopes     []scope  `json:"scope"`
	Visibility []string `json:"visibility"`
}

func (a access) validate() error {
	if len(a.Scopes) == 0 || len(a.Visibility) == 0 || len(a.Scopes) > 32 || len(a.Visibility) > 3 {
		return errDenied
	}
	for _, s := range a.Scopes {
		if !s.valid() {
			return errDenied
		}
	}
	for _, v := range a.Visibility {
		if !validVisibility(v) {
			return errDenied
		}
	}
	return nil
}

func (a access) permits(s scope, visibility string) bool {
	return (slices.Contains(a.Scopes, s) || a.allTopics && (s.Kind == "project" || s.Kind == "direction")) && (slices.Contains(a.Visibility, visibility) || slices.Contains(a.Visibility, canonicalVisibility(visibility)))
}

type sourceRef struct {
	ID       string `json:"source_id"`
	Segment  string `json:"segment,omitempty"`
	Revision uint64 `json:"source_revision"`
}

func (s sourceRef) valid() bool {
	return validCoordinate(s.ID) && (s.Segment == "" || validCoordinate(s.Segment)) && s.Revision > 0
}

func (s sourceRef) documentID() string { return "doc-" + digest([]string{s.ID, s.Segment}) }

func sourceTag(id, epoch string) string {
	return "persona-source:" + digest([]string{id, epoch})
}

type documentRecord struct {
	// Freeze the scope with the intent so retries and readback agree after a mode switch.
	DocumentOnly bool      `json:"document_only,omitempty"`
	SourceScoped bool      `json:"source_scoped,omitempty"`
	Epoch        string    `json:"epoch,omitempty"`
	Project      string    `json:"project,omitempty"`
	Topic        string    `json:"topic,omitempty"`
	Source       sourceRef `json:"source"`
	Scope        scope     `json:"scope"`
	Visibility   string    `json:"visibility"`
	Categories   []string  `json:"categories"`
	Digest       string    `json:"digest"`
	ContentHash  string    `json:"content_hash"`
	Operations   []string  `json:"operations,omitempty"`
	Uncommitted  bool      `json:"uncommitted,omitempty"`
	Superseded   bool      `json:"superseded,omitempty"`
	Purged       bool      `json:"purged,omitempty"`
}

func (d documentRecord) committed() bool { return !d.Uncommitted && !d.Purged && !d.Superseded }

func (d documentRecord) scopeTags() []string {
	tags := []string{managedTag, d.Scope.tag(), visibilityTag(d.Visibility)}
	if d.Project != "" {
		tags = append(tags, projectTag(d.Project))
	}
	if d.SourceScoped {
		tags = append(tags, sourceTag(d.Source.ID, d.Epoch))
	}
	return tags
}

func (d documentRecord) observationTags() []string {
	if d.DocumentOnly {
		return d.tags()
	}
	return d.scopeTags()
}

func (d documentRecord) tags() []string {
	tags := append(d.scopeTags(), documentTag(d.Source.documentID()))
	if d.Topic != "" {
		tags = append(tags, topicTag(d.Topic))
	}
	return tags
}

func visibilityTag(v string) string { return "persona-visibility:" + v }
func documentTag(id string) string  { return "persona-document:" + id }

func hasTags(actual, required []string) bool {
	for _, tag := range required {
		if !slices.Contains(actual, tag) {
			return false
		}
	}
	return true
}

type modelRecord struct {
	ID         string   `json:"id"`
	Scope      scope    `json:"scope"`
	Visibility string   `json:"visibility"`
	Revision   uint64   `json:"revision"`
	Digest     string   `json:"digest"`
	Generation uint64   `json:"generation"`
	Operations []string `json:"operations,omitempty"`
}

type receipt struct {
	OperationID       string   `json:"operation_id"`
	Status            string   `json:"status"`
	BankID            string   `json:"bank_id"`
	DocumentID        string   `json:"document_id,omitempty"`
	ModelID           string   `json:"mental_model_id,omitempty"`
	Revision          uint64   `json:"revision,omitempty"`
	ProviderOperation string   `json:"provider_operation_id,omitempty"`
	Verified          []string `json:"verified,omitempty"`
	Pending           []string `json:"pending,omitempty"`
	RebuildRequired   bool     `json:"rebuild_bank_required,omitempty"`
}

type savedReceipt struct {
	Fingerprint string  `json:"fingerprint"`
	Scope       scope   `json:"scope"`
	Visibility  string  `json:"visibility"`
	Result      receipt `json:"receipt"`
}

type intent struct {
	Kind        string          `json:"kind"`
	ID          string          `json:"id"`
	Fingerprint string          `json:"fingerprint"`
	Scope       scope           `json:"scope"`
	Visibility  string          `json:"visibility"`
	DocumentID  string          `json:"document_id,omitempty"`
	ProviderID  string          `json:"provider_id,omitempty"`
	Submitting  bool            `json:"submitting,omitempty"`
	Document    *documentRecord `json:"document,omitempty"`
	Model       *modelRecord    `json:"model,omitempty"`
	Purge       *purgePlan      `json:"purge,omitempty"`
}

type bankState struct {
	Epochs     map[string]epochProgress  `json:"epochs,omitempty"`
	Created    bool                      `json:"created"`
	Creating   bool                      `json:"creating,omitempty"`
	Generation uint64                    `json:"generation"`
	Documents  map[string]documentRecord `json:"documents"`
	Models     map[string]modelRecord    `json:"models"`
	Receipts   map[string]savedReceipt   `json:"receipts"`
	Intent     *intent                   `json:"intent,omitempty"`
	Rebuild    bool                      `json:"rebuild_required,omitempty"`
}

type engine struct {
	mu      *sync.RWMutex
	cfg     config
	client  *hindsightClient
	dir     string
	changed func(string)
}

func (e *engine) snapshot() (config, *hindsightClient, string, func(string)) {
	if e.mu != nil {
		e.mu.RLock()
		defer e.mu.RUnlock()
	}
	return e.cfg, e.client, e.dir, e.changed
}

func (e *engine) currentConfig() config {
	if e.mu != nil {
		e.mu.RLock()
		defer e.mu.RUnlock()
	}
	return e.cfg
}

type bank struct {
	id, path, file string
	lock           *os.File
	state          bankState
	client         *hindsightClient
	changed        func(string)
}

func bankIDFor(cfg config, client *hindsightClient, p partition) (string, error) {
	if !cfg.Enabled || client == nil {
		return "", errNotReady
	}
	if p.OwnerID != cfg.OwnerID || !spacePattern.MatchString(p.SpaceID) || !validCoordinate(p.DatasetID) {
		return "", errDenied
	}
	return cfg.BankPrefix + "-" + digest(p)[:32], nil
}

func (e *engine) bankID(p partition) (string, error) {
	cfg, client, _, _ := e.snapshot()
	return bankIDFor(cfg, client, p)
}

func (e *engine) openBank(ctx context.Context, p partition, write bool) (*bank, error) {
	cfg, client, dir, changed := e.snapshot()
	if write && !cfg.AllowWrites {
		return nil, errDenied
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id, err := bankIDFor(cfg, client, p)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "banks", digest(cfg.Endpoint), id+".json")
	b := &bank{id: id, path: "/v1/default/banks/" + id, file: file, client: client, changed: changed}
	if err := b.acquire(ctx); err != nil {
		return nil, err
	}
	return b, nil
}

func (e *engine) bankFor(p partition) (*bank, error) {
	cfg, client, dir, changed := e.snapshot()
	id, err := bankIDFor(cfg, client, p)
	if err != nil {
		return nil, err
	}
	// Ledgers and operation receipts belong to a single service endpoint.
	file := filepath.Join(dir, "banks", digest(cfg.Endpoint), id+".json")
	return &bank{id: id, path: "/v1/default/banks/" + id, file: file, client: client, changed: changed}, nil
}

// A project summary has one current text. Retire its old private segment
// only after the shared replacement passed provider readback. Keep the
// original tags and operation lineage for retries and explicit erasure.
func (s bankState) retirePrivateSummaries() {
	latest := map[string]uint64{}
	for _, d := range s.Documents {
		if d.committed() && canonicalVisibility(d.Visibility) == "shared" && d.Project != "" && d.Source.ID == "project:"+d.Project && d.Scope == (scope{"project", d.Project}) {
			latest[d.Source.ID] = max(latest[d.Source.ID], d.Source.Revision)
		}
	}
	for id, d := range s.Documents {
		if d.committed() && latest[d.Source.ID] > d.Source.Revision && d.Scope == (scope{"global", "main"}) && canonicalVisibility(d.Visibility) == "private" {
			d.Superseded = true
			s.Documents[id] = d
		}
	}
}

func checkBankDir(dir string) error {
	for _, path := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errNotRegular
		}
	}
	return nil
}

func ensureBankDir(dir string) error {
	for _, path := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(path)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return stateError()
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return stateError()
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return stateError()
	}
	if err := checkBankDir(dir); err != nil {
		return stateError()
	}
	return nil
}

func readLedgerFile(path string, maxBytes int64) ([]byte, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, errNotRegular
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		return nil, errNotRegular
	}
	return raw, nil
}

func (b *bank) loadState() (bankState, error) {
	state := bankState{Documents: map[string]documentRecord{}, Models: map[string]modelRecord{}, Receipts: map[string]savedReceipt{}}
	if err := checkBankDir(filepath.Dir(b.file)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return bankState{}, stateError()
	}
	raw, err := readLedgerFile(b.file, maxLedgerBytes)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil || json.Unmarshal(raw, &state) != nil || state.Documents == nil || state.Models == nil || state.Receipts == nil {
		return bankState{}, stateError()
	}
	state.retirePrivateSummaries()
	return state, nil
}

func stateError() error {
	return &ext.Error{Code: "failed", Message: "The Hindsight operation ledger could not be read or saved."}
}

func (b *bank) acquire(ctx context.Context) error {
	if b.lock != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureBankDir(filepath.Dir(b.file)); err != nil {
		return err
	}
	lock, err := openLockFile(b.file + ".lock")
	if err != nil {
		return stateError()
	}
	if err := lockExclusive(lock); err != nil {
		_ = lock.Close()
		return errBusy
	}
	state, err := b.loadState()
	if err != nil {
		_ = lock.Close()
		return err
	}
	b.lock, b.state = lock, state
	return nil
}

func (b *bank) release() {
	if b.lock == nil {
		return
	}
	_ = b.lock.Close()
	b.lock = nil
}

func (b *bank) close() { b.release() }

func (b *bank) update(ctx context.Context, fn func() error) error {
	if err := b.acquire(ctx); err != nil {
		return err
	}
	defer b.release()
	return fn()
}

func (b *bank) save() error {
	b.state.retirePrivateSummaries()
	b.state.retireEpochs()
	raw, err := json.Marshal(b.state)
	if err != nil || int64(len(raw)) > maxLedgerBytes {
		return stateError()
	}
	dir := filepath.Dir(b.file)
	if err := ensureBankDir(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(b.file); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return stateError()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return stateError()
	}
	f, err := os.CreateTemp(dir, ".ledger-*")
	if err != nil {
		return stateError()
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || os.Rename(f.Name(), b.file) != nil {
		return stateError()
	}
	if syncDir(dir) != nil {
		return stateError()
	}
	return nil
}

func (b *bank) readable() error {
	if b.state.Rebuild || (b.state.Intent != nil && b.state.Intent.Kind != "retain") {
		return errBusy
	}
	return nil
}

func (s bankState) recallable(_ access) bool {
	if s.Rebuild {
		return false
	}
	return s.Intent == nil || s.Intent.Kind == "retain"
}

func (b *bank) previous(id, fingerprint string, s scope, v string) (receipt, bool, error) {
	if !validCoordinate(id) {
		return receipt{}, false, invalid("An operation ID is required.")
	}
	if r, ok := b.state.Receipts[id]; ok {
		if r.Fingerprint != fingerprint || r.Scope != s || r.Visibility != v {
			return receipt{}, false, errConflict
		}
		return r.Result, true, nil
	}
	if b.state.Rebuild {
		return receipt{OperationID: id, BankID: b.id, Status: "pending", RebuildRequired: true, Pending: []string{"bank_rebuild"}}, true, nil
	}
	if p := b.state.Intent; p != nil && (p.ID != id || p.Fingerprint != fingerprint) {
		return receipt{}, false, errBusy
	}
	return receipt{}, false, nil
}

func (b *bank) pending(reason string) receipt {
	p := b.state.Intent
	r := receipt{OperationID: p.ID, BankID: b.id, Status: "pending", DocumentID: p.DocumentID, ProviderOperation: p.ProviderID, Pending: []string{reason}, RebuildRequired: b.state.Rebuild}
	if p.Document != nil {
		r.Revision = p.Document.Source.Revision
	}
	if p.Model != nil {
		r.ModelID, r.Revision = p.Model.ID, p.Model.Revision
	}
	return r
}

func (b *bank) finish(r receipt) (receipt, error) {
	p := b.state.Intent
	r.OperationID, r.BankID, r.Status = p.ID, b.id, "complete"
	b.state.Receipts[p.ID] = savedReceipt{Fingerprint: p.Fingerprint, Scope: p.Scope, Visibility: p.Visibility, Result: r}
	b.state.Intent = nil
	if err := b.save(); err != nil {
		return receipt{}, err
	}
	if b.changed != nil {
		b.changed(p.Kind + "_complete")
	}
	return r, nil
}

func (b *bank) begin(p *intent) error {
	b.state.Intent = p
	if err := b.save(); err != nil {
		return err
	}
	if b.changed != nil {
		b.changed(p.Kind + "_pending")
	}
	return nil
}

func (e *engine) deadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeoutSec := e.currentConfig().TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 120
	}
	return context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
}
