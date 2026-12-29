package memoryhost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const methodMemoryRetain = ext.MemoryRetainMethod
const supersedeMethod = "experimental_supersede"

var ErrRetainPending = errors.New("memory retain receipt is pending")

func archiveWriter(c *Config) *Binding {
	if c == nil || c.Primary == nil {
		return nil
	}
	b := c.Primary
	if !b.Write || b.OwnerID == "" || !allowsSpace(*b, kbwire.RetainArchiveSpace) ||
		!allowsWrite(*b, kbwire.RetainArchiveVisibility) {
		return nil
	}
	return b
}

// MemoryRetainConfigured is checked when the archive's lanes are built.
// Configuration is loaded before either manager starts its worker loops.
func (h *Service) MemoryRetainConfigured() bool {
	if h == nil {
		return false
	}
	if h.started() && h.sources != nil {
		return h.MemoryRetainConsumer() != ""
	}
	return archiveWriter(h.config) != nil
}

func (h *Service) WorkerMemoryWritable() bool {
	g, ok := h.retainGrant()
	return ok && allowsWrite(*g.binding, kbwire.RetainWorkerVisibility)
}

type retainGrant struct {
	supersede bool
	config    *Config
	binding   *Binding
	target    assistantwire.PurgeTarget
	epoch     uint64
	consumer  kbwire.EventConsumer
}

func (h *Service) retainGrant() (retainGrant, bool) {
	if h == nil || !h.started() || h.sources == nil || h.member() {
		return retainGrant{}, false
	}
	ps := h.sources
	cfg := ps.tracker.EngineConfig()
	b := archiveWriter(cfg)
	if b == nil {
		return retainGrant{}, false
	}
	p, epoch := ps.registry.SnapshotExactWithSettingsEpoch(b.Extension)
	if !Matches(*b, p) || epoch&1 != 0 || p.Manifest == nil || !slices.Contains(p.Manifest.Items("memory_sources"), b.Contribution) {
		return retainGrant{}, false
	}
	// A read-only contribution, including one from an older peer, must
	// never be probed with private source text to discover retain support.
	if !slices.ContainsFunc(p.Manifest.MemorySources(), func(source extension.MemorySourceItem) bool {
		return source.ID == b.Contribution && slices.Contains(source.Methods, extension.MemorySourceRetainMethod)
	}) {
		return retainGrant{}, false
	}
	target := assistantwire.PurgeTarget{
		Installation: db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt),
		Dataset:      b.Dataset,
	}
	consumer := kbwire.EventConsumer("memory-retain:" + retainIdentity(target.Installation, b.Contribution, b.Dataset, string(b.OwnerID)))
	supersede := slices.ContainsFunc(p.Manifest.MemorySources(), func(source extension.MemorySourceItem) bool {
		return source.ID == b.Contribution && slices.Contains(source.Methods, supersedeMethod)
	})
	return retainGrant{supersede: supersede, config: cfg, binding: b, target: target, epoch: epoch, consumer: consumer}, true
}

func retainIdentity(parts ...string) string {
	raw, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (h *Service) MemoryRetainConsumer() kbwire.EventConsumer {
	grant, ok := h.retainGrant()
	if !ok {
		return ""
	}
	return grant.consumer
}

func (h *Service) MemoryRetainAllowed(ctx context.Context, consumer kbwire.EventConsumer, categories []string) (bool, error) {
	grant, ok := h.retainGrant()
	if !ok || grant.consumer != consumer {
		return false, ErrSourceChanged
	}
	return h.retainCategoriesAllowed(ctx, grant.binding.Extension, categories)
}

func (h *Service) retainCategoriesAllowed(ctx context.Context, extensionID string, categories []string) (bool, error) {
	if categories == nil || slices.ContainsFunc(categories, func(category string) bool { return !kbwire.IsSensitiveCategory(category) }) {
		return false, nil
	}
	if len(categories) == 0 {
		return true, nil
	}
	store, ok := h.store.(interface {
		ExtensionTrusts(context.Context) (map[string]db.ExtensionTrust, error)
	})
	if !ok {
		return false, memorypurge.ErrUnavailable
	}
	trusts, err := store.ExtensionTrusts(ctx)
	if err != nil {
		return false, err
	}
	trust := trusts[extensionID]
	return trust.Trust == assistantwire.ExtensionTrustOwner || !slices.ContainsFunc(categories, func(category string) bool {
		return !slices.Contains(trust.Categories, category)
	}), nil
}

// Use the SDK retain envelope for an explicitly declared
// memory_sources method. The source field is the versioned source reference.
// The stream position supplies an increasing revision for a stable segment.
type memoryRetainSourceRef = ext.MemoryRetainSourceRef
type memoryRetainScope = ext.MemoryRetainScope
type RetainParams = ext.MemoryRetainParams

// Old private project summaries used global/main. Keep that scope so a
// retry can match the original operation fingerprint.
func legacyRetainScope(project string, shared bool) memoryRetainScope {
	if shared && project != "" {
		return memoryRetainScope{Kind: "project", ID: project}
	}
	return memoryRetainScope{Kind: "global", ID: "main"}
}

func retainParams(grant retainGrant, event kbwire.DurableEvent, material kbwire.RetainMaterial) RetainParams {
	ref := material.Ref
	b := grant.binding
	visibility := kbwire.RetainArchiveVisibility
	if material.SharedWithWorkers {
		visibility = kbwire.RetainWorkerVisibility
	}
	project := material.Project
	source := string(ref.SourceID)
	if slug, ok := strings.CutPrefix(source, "project:"); ok {
		project = slug
	}
	if slug, ok := strings.CutPrefix(source, "entity:projects:"); ok {
		project = slug
	}
	var topic string
	if ref.Kind == kbwire.SourceSummary {
		if slug, ok := strings.CutPrefix(source, "topic:"); ok {
			topic = slug
		}
	}
	if slug, ok := strings.CutPrefix(source, "entity:topics:"); ok {
		topic = slug
	}
	coordinate := retainSourceCoordinate(event.StreamID, ref.SourceID, ref.SourceEpoch, ref.Day, event.Position)
	// Person profiles have one private document per source ID. Preserve the
	// original unsegmented coordinate when replacing an imported profile.
	if ref.Kind == kbwire.SourceSummary && strings.HasPrefix(source, "person:") {
		coordinate.Segment = ""
	}
	// Each authorized timeline entry is independent of the replaceable summary.
	if ref.Kind == kbwire.SourceSummary && (strings.HasPrefix(string(ref.SourceRevision), "log-") || strings.HasPrefix(string(ref.SourceRevision), "decision-")) {
		coordinate.Segment = retainIdentity(coordinate.Segment, string(ref.SourceRevision))
	}
	// Providers bind a document's visibility to (source ID, segment). A new
	// shared revision must not overwrite or relabel an older private summary.
	if material.SharedWithWorkers && ref.Kind == kbwire.SourceSummary {
		coordinate.Segment = retainIdentity(coordinate.Segment, project, visibility)
	}
	var epoch string
	var segments []string
	if ref.Kind == "" {
		epoch = string(ref.SourceEpoch)
		if ref.EpochStart {
			for _, part := range event.SourceRefs {
				if part.Day != "" {
					segments = append(segments, retainIdentity(string(event.StreamID), epoch, part.Day))
				}
			}
		}
	}
	return RetainParams{
		Epoch: epoch, EpochSegments: segments,
		Space: "main", Project: project, Topic: topic, Async: true, Contribution: b.Contribution, ContractVersion: ContractVersion, OwnerID: string(b.OwnerID), SpaceID: "main", DatasetID: b.Dataset,
		OperationID: "retain-" + retainIdentity(string(grant.consumer), string(event.StreamID), string(event.EventID), ref.Day),
		SourceRef:   coordinate,
		Scope:       legacyRetainScope(project, material.SharedWithWorkers), Visibility: visibility,
		Categories: material.Categories, Context: material.Context, Content: material.Content, Timestamp: ref.ObservedAt.Format(time.RFC3339Nano),
	}
}

func retainSourceCoordinate(stream kbwire.EventStreamID, source kbwire.SourceID, epoch kbwire.SourceEpoch, day string, position kbwire.EventPosition) memoryRetainSourceRef {
	return memoryRetainSourceRef{ID: string(source), Segment: retainIdentity(string(stream), string(epoch), day), Revision: uint64(position)}
}

// SupersedeMemorySummary uses only the source coordinate. Older writers
// do not advertise this optional method and never receive an empty retain.
func (h *Service) SupersedeMemorySummary(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, ref kbwire.DurableSourceRef) error {
	grant, ok := h.retainGrant()
	if !ok || consumer != grant.consumer {
		return ErrSourceChanged
	}
	if !grant.supersede {
		return nil
	}
	if ref.Kind != kbwire.SourceSummary || event.StreamID == "" || event.Position <= 0 || event.EventID == "" || !slices.ContainsFunc(event.SourceRefs, ref.Equal) {
		return ErrMemoryRequestInvalid
	}
	m := kbwire.RetainMaterial{Ref: ref, Categories: []string{}}
	if err := h.dispatchRetain(ctx, grant, event, m, nil); err != nil {
		return err
	}
	// A project can have both the original private segment and a shared replacement.
	if slug, ok := strings.CutPrefix(string(ref.SourceID), "project:"); ok && allowsWrite(*grant.binding, kbwire.RetainWorkerVisibility) {
		m.Project, m.SharedWithWorkers = slug, true
		return h.dispatchRetain(ctx, grant, event, m, nil)
	}
	return nil
}

// RetainMemorySource is called only with a staged source revision. Recheck
// the grant and the purge policy before the process receives any text.
func (h *Service) RetainMemorySource(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, material kbwire.RetainMaterial, reserve func() (func(), error)) error {
	grant, ok := h.retainGrant()
	if !ok || consumer != grant.consumer {
		return ErrSourceChanged
	}
	if material.SharedWithWorkers {
		ref := material.Ref
		remember := ref.Kind == kbwire.SourceRemember && strings.HasPrefix(string(ref.SourceID), "shared:")
		summary := ref.Kind == kbwire.SourceSummary && material.Project != "" && string(ref.SourceID) == "project:"+material.Project
		if (!remember && !summary) || len(material.Categories) > 0 || !allowsWrite(*grant.binding, kbwire.RetainWorkerVisibility) {
			return ErrReadNotGranted
		}
	}
	if reserve == nil || event.Position <= 0 || event.StreamID == "" || event.EventID == "" || !slices.ContainsFunc(event.SourceRefs, material.Ref.Equal) ||
		strings.TrimSpace(material.Content) == "" || len(material.Content) > kbwire.RetainContentMost || !utf8.ValidString(material.Content) || strings.ContainsRune(material.Content, 0) ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(material.Content))) != material.Ref.Digest {
		return ErrMemoryRequestInvalid
	}
	return h.dispatchRetain(ctx, grant, event, material, reserve)
}

func (h *Service) dispatchRetain(ctx context.Context, grant retainGrant, event kbwire.DurableEvent, material kbwire.RetainMaterial, reserve func() (func(), error)) error {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	ctx, err := memorypurge.CaptureWork(ctx, h.store)
	if err != nil {
		return err
	}
	ledger, err := memorypurge.Load(ctx, st)
	if err != nil {
		return err
	}
	if memorypurge.ArchiveBlocked(ledger) || memorypurge.TargetBlocked(ledger, grant.target) {
		return memorypurge.ErrRevoked
	}
	ps, b := h.sources, grant.binding
	hp := ps.lookup(b.Extension)
	if !memoryRuntimeEpoch(hp, grant.epoch) {
		return ErrSourceChanged
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(b.TimeoutMS)*time.Millisecond)
	defer cancel()
	caller, gen, _, err := ps.tracker.processCaller(hp, b.Extension, ctx)
	if err != nil {
		return err
	}
	if process, ok := caller.(memoryProcessCaller); ok {
		var bound bool
		var stop context.CancelFunc
		ctx, stop, bound = process.proc.BindRun(ctx)
		if !bound {
			return ErrSourceChanged
		}
		defer stop()
	}
	current := func() bool {
		return ps.tracker.EngineConfig() == grant.config && ps.memorySourceCurrent(b.Extension, hp, grant.epoch, gen) && !h.member()
	}
	params := retainParams(grant, event, material)
	method := methodMemoryRetain
	if reserve == nil {
		method = "memory." + supersedeMethod
		params.Async, params.Timestamp = false, ""
		params.OperationID = "supersede-" + retainIdentity(params.OperationID, params.SourceRef.Segment)
		reserve = func() (func(), error) { return func() {}, nil }
	}
	var raw json.RawMessage
	var release, finish func()
	err = memorypurge.CommitWork(ctx, func() error {
		if !current() {
			return ErrSourceChanged
		}
		allowed, err := h.retainCategoriesAllowed(ctx, b.Extension, params.Categories)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrReadNotGranted
		}
		release, err = reserve()
		if err != nil {
			return err
		}

		if method == methodMemoryRetain && material.Ref.ChatID != "" && !slices.Contains(ledger.Installations, grant.target) {
			if err := memorypurge.RegisterDispatch(ctx, grant.target); err != nil {
				release()
				return err
			}
		}
		finish = memorypurge.BeginDispatch(grant.target)
		return nil
	})
	if err != nil {
		return err
	}
	defer finish()
	defer release()
	// Keep the classification reservation only until the frame is written.
	// Neither a stalled transport nor a slow reply holds the policy lock.
	if err := memorypurge.CheckWork(ctx); err != nil {
		return err
	}
	callCtx := rpc.WithAfterDispatched(ctx, release)
	err = fencedMemoryCaller{caller, current}.Call(callCtx, method, params, &raw)
	if err != nil {
		var remote *rpc.Error
		if errors.As(err, &remote) && remote.Code == "conflict" && current() && ctx.Err() == nil && memorypurge.CheckWork(ctx) == nil {
			if len(params.Categories) > 0 {
				return kbwire.ErrRetainClassifiedConflict
			}
			// Older engines bind a remembered source to its original project.
			// Only a definitive rejection of a revision can settle this event.
			if material.Ref.Kind == kbwire.SourceRemember && material.Ref.Revision > 1 {
				return kbwire.ErrRetainRememberConflict
			}
		}
		return err
	}
	if !current() {
		return ErrSourceChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := memorypurge.CheckWork(ctx); err != nil {
		return err
	}
	return verifyRetainReceipt(raw, params)
}

func verifyRetainReceipt(raw json.RawMessage, params RetainParams) error {
	var receipt ext.MemoryRetainResult
	if len(raw) > memoryrpc.MaxResponseBytes || memoryrpc.DecodeObject(raw, &receipt) != nil || receipt.OperationID != params.OperationID {
		return ErrMemoryResponseInvalid
	}
	if receipt.Status == "submitted" && params.Async && receipt.ProviderOperation != "" && len(receipt.ProviderOperation) <= 256 && receipt.Revision == params.SourceRef.Revision {
		return &kbwire.RetainSubmitted{Project: params.Project, Shared: params.Visibility == kbwire.RetainWorkerVisibility, Operation: receipt.OperationID, Provider: receipt.ProviderOperation}
	}
	if receipt.Status == "pending" {
		return ErrRetainPending
	}
	if receipt.Status != "complete" || receipt.DocumentID == "" || receipt.Revision != params.SourceRef.Revision || len(receipt.Pending) != 0 {
		return ErrMemoryResponseInvalid
	}
	return nil
}

// PollMemoryRetain checks a previously accepted operation without sending
// text, and cannot switch to a replacement installation after a restart.
func (h *Service) PollMemoryRetain(ctx context.Context, consumer kbwire.EventConsumer, r kbwire.RetainSubmitted) (string, error) {
	g, ok := h.retainGrant()
	if !ok || g.consumer != consumer {
		return "", ErrSourceChanged
	}
	b, ps := g.binding, h.sources
	hp := ps.lookup(b.Extension)
	if !memoryRuntimeEpoch(hp, g.epoch) {
		return "", ErrSourceChanged
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(b.TimeoutMS)*time.Millisecond)
	defer cancel()
	caller, gen, _, err := ps.tracker.processCaller(hp, b.Extension, ctx)
	if err != nil {
		return "", err
	}
	current := func() bool {
		return ps.tracker.EngineConfig() == g.config && ps.memorySourceCurrent(b.Extension, hp, g.epoch, gen) && !h.member()
	}
	visibility := kbwire.RetainArchiveVisibility
	if r.Shared {
		visibility = kbwire.RetainWorkerVisibility
	}
	params := ext.MemoryReceiptParams{Space: "main", Project: r.Project, Contribution: b.Contribution, ContractVersion: ContractVersion, OwnerID: string(b.OwnerID), SpaceID: "main", DatasetID: b.Dataset, OperationID: r.Operation, Scopes: []memoryRetainScope{legacyRetainScope(r.Project, r.Shared)}, Visibility: []string{visibility}}
	var raw json.RawMessage
	if err := (fencedMemoryCaller{caller, current}).Call(ctx, ext.MemoryReceiptMethod, params, &raw); err != nil {
		return "", err
	}
	var result ext.MemoryRetainResult
	if !current() || len(raw) > memoryrpc.MaxResponseBytes || memoryrpc.DecodeObject(raw, &result) != nil || result.OperationID != r.Operation || result.ProviderOperation != r.Provider {
		return "", ErrMemoryResponseInvalid
	}
	return result.Status, nil
}

// ArchiveTarget returns the currently authorized installation and dataset.
func (h *Service) ArchiveTarget() (assistantwire.PurgeTarget, bool) {
	g, ok := h.retainGrant()
	return g.target, ok
}
