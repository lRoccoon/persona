// Command hindsight-memory connects Persona's memory source to Hindsight.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

const extensionID = "hindsight-memory"
const contributionID = extensionID

func protocolManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || (fields["tags"] == nil && fields["icon"] == nil) {
		return raw
	}
	delete(fields, "tags")
	delete(fields, "icon")
	result, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return result
}

func main() {
	sig, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := program(nil)
	if len(os.Args) > 1 && os.Args[1] == "manifest" && len(p.Manifest) > 0 {
		_, _ = os.Stdout.Write(append(protocolManifest(p.Manifest), '\n'))
		return
	}
	err := ext.Serve(sig, os.Stdin, os.Stdout, p)
	if err != nil && !errors.Is(err, io.EOF) && sig.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func program(client *http.Client) ext.Program {
	var about struct{ Version string }
	_ = json.Unmarshal(manifest, &about)
	e := &engine{mu: &sync.RWMutex{}}
	return ext.Program{
		ID: extensionID, Version: about.Version, Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			if in == nil {
				return nil, invalid("Missing Hindsight initialization parameters.")
			}
			if ctx == nil {
				ctx = context.Background()
			}
			var cfg config
			if err := in.Config(&cfg); err != nil {
				return nil, invalid("Invalid Hindsight configuration.")
			}
			key := in.Secrets["api_key"]
			cfg, err := normalizeConfig(cfg, key)
			if err != nil {
				return nil, err
			}
			if !in.On("memory_sources", contributionID) || !grantedEndpoint(cfg.Endpoint, in.Granted.Network) {
				cfg.Enabled, cfg.AllowWrites = false, false
			}
			var (
				nextDir     string
				nextClient  *hindsightClient
				nextChanged func(string)
			)
			if cfg.Enabled {
				if !filepath.IsAbs(in.Info().DataDir) {
					return nil, invalid("Hindsight requires the host's extension data directory.")
				}
				nextDir = in.Info().DataDir
				nextClient = newClient(ctx, cfg, key, client)
				var generation atomic.Uint64
				nextChanged = func(reason string) {
					if hub == nil {
						return
					}
					_ = hub.Notify("memory.changed", map[string]any{"contribution": contributionID, "data_generation": generation.Add(1), "reason": reason})
				}
			}
			e.mu.Lock()
			prevClient := e.client
			e.cfg = cfg
			e.dir = nextDir
			e.client = nextClient
			e.changed = nextChanged
			e.mu.Unlock()
			if prevClient != nil && prevClient.http != nil && prevClient != nextClient {
				prevClient.http.CloseIdleConnections()
			}
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"memory":   e.handleMemory,
			"settings": settingsCheck,
		},
	}.WithScopedMemory(contributionID)
}

func grantedEndpoint(endpoint string, network []string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return false
	}
	return slices.Contains(network, "config:endpoint:http") || (u.Scheme == "https" && slices.Contains(network, "config:endpoint")) || slices.Contains(network, u.Hostname())
}

func settingsCheck(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var p wire.SettingsCheckParams
	var cfg config
	if json.Unmarshal(raw, &p) != nil || json.Unmarshal(p.Config, &cfg) != nil {
		return wire.SettingsCheckResult{Error: "Invalid Hindsight configuration."}, nil
	}
	key := p.Secrets["api_key"]
	cfg, err := normalizeConfig(cfg, key)
	if err != nil {
		return wire.SettingsCheckResult{Error: err.Error()}, nil
	}
	if !cfg.Enabled {
		return wire.SettingsCheckResult{Ok: true}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c := newClient(ctx, cfg, key, ext.SettingsCheckClient(p))
	defer c.http.CloseIdleConnections()
	// The bank list is authenticated, unlike the public health probe. The
	// check does not create a bank or retain/query any memory.
	var probe struct {
		Total *int `json:"total"`
	}
	if err := c.request(ctx, http.MethodGet, "/v1/default/banks?limit=1", nil, &probe); err != nil || probe.Total == nil {
		return wire.SettingsCheckResult{Error: "Cannot access the configured Hindsight service. Check the endpoint and API key."}, nil
	}
	return wire.SettingsCheckResult{Ok: true}, nil
}

type receiptRequest struct {
	Space   string `json:"space,omitempty"`
	Project string `json:"project,omitempty"`
	Topic   string `json:"topic,omitempty"`
	access
	OperationID string `json:"operation_id"`
}

func (e *engine) operationReceipt(ctx context.Context, p receiptRequest) (receipt, error) {
	if p.Space != "" {
		if p.SpaceID != "" && p.SpaceID != p.Space {
			return receipt{}, errDenied
		}
		p.SpaceID = p.Space
	}
	if p.SpaceID == "" {
		p.SpaceID = "main"
	}
	for i, v := range p.Visibility {
		p.Visibility[i] = canonicalVisibility(v)
	}
	if err := p.access.validate(); err != nil {
		return receipt{}, err
	}
	if !validCoordinate(p.OperationID) {
		return receipt{}, invalid("An operation ID is required.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, false)
	if err != nil {
		return receipt{}, err
	}
	defer b.close()
	matches := func(d documentRecord) bool {
		return (p.Project == "" || p.Project == d.projectID()) && (p.Topic == "" || p.Topic == d.knowledgeTopic())
	}
	if r, ok := b.state.Receipts[p.OperationID]; ok {
		if !matches(b.state.Documents[r.Result.DocumentID]) {
			return receipt{}, errDenied
		}
		if !p.access.permits(r.Scope, r.Visibility) {
			return receipt{}, errDenied
		}
		if r.Result.Status == "submitted" {
			return b.pollSubmission(ctx, r)
		}
		return r.Result, nil
	}
	in := b.state.Intent
	if in == nil || in.ID != p.OperationID || !p.access.permits(in.Scope, in.Visibility) {
		return receipt{}, errDenied
	}
	if (p.Project != "" || p.Topic != "") && (in.Document == nil || !matches(*in.Document)) {
		return receipt{}, errDenied
	}
	return b.pending("retry_operation"), nil
}

// The manifest declares retain so the host can authorize archive delivery.
// Lifecycle methods require the trusted host's v2 envelope and opt-in settings.
func (e *engine) handleMemory(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "entries" {
		var env entriesEnvelope
		if json.Unmarshal(raw, &env) != nil {
			return nil, invalid("Invalid memory.entries parameters.")
		}
		result, err := e.answerEntries(ctx, env)
		for i := range result.Entries {
			entry := &result.Entries[i]
			entry.SourceRef = portableSource(entry.SourceRef)
			for j, ref := range entry.SourceRefs {
				entry.SourceRefs[j] = portableSource(ref)
			}
		}
		return result, err
	}
	var envelope struct {
		Contribution string `json:"contribution"`
		Version      int    `json:"contract_version"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Contribution != contributionID || envelope.Version != 2 {
		return nil, ext.UnknownMethod("memory." + method)
	}
	methods := ext.Methods{
		"forget": safeMethod(e.forgetRPC), "retain": e.retainRPC, "recall": e.recallRPC,
		"experimental_supersede": safeMethod(e.supersedeSummary),
		"purge":                  safeMethod(e.purge), "receipt": safeMethod(e.operationReceipt),
	}
	return methods.For(contributionID)(ctx, method, raw)
}

func safeMethod[P, R any](f func(context.Context, P) (R, error)) ext.MethodFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p P
		if json.Unmarshal(raw, &p) != nil {
			return nil, invalid("Invalid memory operation parameters.")
		}
		return f(ctx, p)
	}
}

type forgetEnvelope struct {
	ext.MemoryForgetParams
	Space   string `json:"space,omitempty"`
	Project string `json:"project,omitempty"`
	Topic   string `json:"topic,omitempty"`
}

func (e *engine) forgetRPC(ctx context.Context, p forgetEnvelope) (ext.MemoryForgetResult, error) {
	if p.Space != "" {
		if p.SpaceID != "" && p.SpaceID != p.Space {
			return ext.MemoryForgetResult{}, errDenied
		}
		p.SpaceID = p.Space
	}
	if p.SpaceID == "" {
		p.SpaceID = "main"
	}
	return e.forgetScoped(ctx, p.MemoryForgetParams, p.Project, p.Topic)
}

func (e *engine) forget(ctx context.Context, p ext.MemoryForgetParams) (ext.MemoryForgetResult, error) {
	return e.forgetScoped(ctx, p, "", "")
}

// forget translates a portable source coordinate into provider-specific
// lineage checks. Never report a missing count as zero.
func (e *engine) forgetScoped(ctx context.Context, p ext.MemoryForgetParams, project, topic string) (ext.MemoryForgetResult, error) {
	part := partition{p.OwnerID, p.SpaceID, p.DatasetID}
	src := sourceRef(p.Source)
	sc := scope(p.Scope)
	if !validCoordinate(p.PurgeID) || !src.valid() || !sc.valid() || !validVisibility(p.Visibility) {
		return ext.MemoryForgetResult{}, errDenied
	}
	remaining := 1
	result := ext.MemoryForgetResult{ID: p.PurgeID, Remaining: &remaining}
	b, err := e.openBank(ctx, part, true)
	if err != nil {
		return result, err
	}
	id := src.documentID()
	doc, known := b.state.Documents[id]
	active := b.state.Intent != nil && b.state.Intent.DocumentID == id
	b.close()
	if known && !doc.Purged && (project != "" && project != doc.projectID() || topic != "" && topic != doc.knowledgeTopic()) {
		return result, errConflict
	}
	if known && canonicalVisibility(doc.Visibility) == canonicalVisibility(p.Visibility) {
		p.Visibility = doc.Visibility
	}
	if known && (doc.Visibility != p.Visibility || doc.Scope != sc || doc.Source.Revision > src.Revision) {
		return result, errConflict
	}
	if !active && (!known || doc.Purged) {
		if b.state.Rebuild {
			return result, errBusy
		}
		if b.state.Created && !b.absent(ctx, b.path+"/documents/"+id) {
			return result, nil
		}
		if !b.state.Created {
			ids, err := b.client.bankIDs(ctx)
			if err != nil || slices.Contains(ids, b.id) {
				return result, err
			}
		}
		remaining = 0
		return result, nil
	}
	if p.Readback {
		return result, nil
	}
	r, err := e.purge(ctx, purgeRequest{partition: part, PurgeID: p.PurgeID, Source: src, Scope: sc, Visibility: p.Visibility})
	if err == nil && r.Status == "complete" && r.OperationID == p.PurgeID && r.DocumentID == id {
		remaining = 0
	}
	return result, err
}

// Historical import formats are private to this adapter.
func portableSource(ref string) string {
	if note, ok := strings.CutPrefix(ref, "legacy-md:"); ok {
		return "external:" + note
	}
	if entity, ok := strings.CutPrefix(ref, "kb-backfill:"); ok {
		kind, rest, ok := strings.Cut(entity, ":")
		if !ok {
			return ""
		}
		id, _, _ := strings.Cut(rest, ":")
		return "entity:" + kind + ":" + id
	}
	return ref
}
