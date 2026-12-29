package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type MemorySourceRead = memoryhost.MemorySourceRead
type MemoryReadBounds = memoryhost.MemoryReadBounds

func DefaultMemoryReadBounds() MemoryReadBounds { return memoryhost.DefaultMemoryReadBounds() }

func (hp *hubExtension) MemoryProcess() *host.Proc          { return hp.proc }
func (hp *hubExtension) MemoryEpoch() *uint64               { return hp.settingsEpoch }
func (hp *hubExtension) MemorySignals() *memoryhost.Signals { return &hp.memorySignals }

func (ps *extensions) memoryHost() *memoryhost.Sources {
	if ps == nil {
		return nil
	}
	lookup := func(id string) memoryhost.Runtime {
		if hp := ps.runtimeAt(id); hp != nil {
			return hp
		}
		return nil
	}
	notify := func() {
		if ps.h != nil {
			ps.h.notifyMemorySourcesChanged(ps.runtimeContext(nil))
		}
	}
	return memoryhost.NewSources(ps.reg, &ps.memory, lookup, sameExtensionRevision, notify, ps.logf)
}

func (h *Manager) memoryService() *memoryhost.Service {
	if h == nil {
		return nil
	}
	var cfg *memoryhost.Config
	if h.cfg != nil {
		cfg = h.cfg.ExtensionMemoryEngines
	}
	var sources *memoryhost.Sources
	if h.startedNow() {
		sources = h.extensions.memoryHost()
	}
	return memoryhost.New(sources, h.store, h.isMember, h.startedNow, cfg)
}

func (h *Manager) resolvePurgeEngine(target assistantwire.PurgeTarget) memorypurge.Engine {
	return h.memoryService().ResolvePurgeEngine(target)
}

// OnMemorySourcesChanged registers a non-blocking callback invoked whenever a running memory extension reports a
// live data mutation via the "memory.changed" event so downstream caches can refresh immediately without waiting
// for the periodic polling interval.
func (h *Manager) OnMemorySourcesChanged(fn func(context.Context)) {
	if fn == nil {
		h.memorySourcesChangedCb.Store(nil)
		return
	}
	h.memorySourcesChangedCb.Store(&fn)
}

func (h *Manager) notifyMemorySourcesChanged(ctx context.Context) {
	if h == nil {
		return
	}
	if cb := h.memorySourcesChangedCb.Load(); cb != nil && *cb != nil {
		(*cb)(ctx)
	}
}

// memoryConnector says whether connector c is an extension's that declares memory_sources: the extension that runs it
// when one does (ownerOf), so a connector id another extension also names decides nothing; else (none runs it now)
// any extension that declares it and contributes c's id, the stricter reading.
func (ps *extensions) memoryConnector(c connector.Connector) bool {
	if ps == nil || ps.reg == nil || c == nil {
		return false
	}
	if hp := ps.ownerOf(c); hp != nil {
		return extension.DeclaresMemorySources(ps.reg.Get(hp.id))
	}
	return memoryhost.MemoryConnectorIn(ps.reg.List(), c.ID())
}

// memoryWithheld says whether name is a read tool of a connector that an extension declaring memory_sources
// contributes: the assistant's conversations are not offered it, nor may they call it, as what it reads would reach
// them around the hub's filter (decisions_query recalls the entries instead). Its writes, and what coding Agents get
// of it (agent_tools), stay as they were.
func (h *Manager) memoryWithheld(name string) bool {
	if h.connectors == nil || h.extensions == nil || !h.connectors.ReadOnly(name) {
		return false
	}
	return h.extensions.memoryConnector(h.connectors.Owner(name))
}

// withoutMemoryReads is tools without the ones memoryWithheld withholds.
func (h *Manager) withoutMemoryReads(tools []proto.Tool) []proto.Tool {
	return slices.DeleteFunc(tools, func(t proto.Tool) bool { return h.memoryWithheld(t.Name) })
}

// memoryWithheldResult is the answer to a call of a withheld tool.
func memoryWithheldResult(name string) proto.ToolResult {
	return proto.TextResult(name+" is not offered in the assistant's conversations: Persona reads this extension's memory itself "+
		"and puts what each conversation may use in its context; decisions_query recalls more.", true)
}

func (h *Manager) MemorySourcesGeneration() uint64 {
	return h.memoryService().MemorySourcesGeneration()
}

func (h *Manager) MemorySourceReads(ctx context.Context, b MemoryReadBounds) []MemorySourceRead {
	return h.memoryService().MemorySourceReads(ctx, b)
}

func (h *Manager) MemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams) []MemorySourceRead {
	return h.memoryService().MemorySceneReads(ctx, b, scene)
}

func (h *Manager) PrimaryMemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []MemorySourceRead {
	return h.memoryService().PrimaryMemorySceneReads(ctx, b, scene, includeAssistantOnly)
}

func (h *Manager) MemorySceneConfigured() bool {
	return h.memoryService().MemorySceneConfigured()
}

func (h *Manager) LocalPrimaryMemory() bool {
	return h.memoryService().LocalPrimaryMemory()
}

func (h *Manager) PrimaryMemoryConfigured() bool {
	return h.memoryService().PrimaryMemoryConfigured()
}

func (h *Manager) MemoryRetainConfigured() bool {
	return h.memoryService().MemoryRetainConfigured()
}

func (h *Manager) WorkerMemoryWritable() bool {
	return h.memoryService().WorkerMemoryWritable()
}

func (h *Manager) MemoryRetainConsumer() kbwire.EventConsumer {
	return h.memoryService().MemoryRetainConsumer()
}

func (h *Manager) MemoryRetainAllowed(ctx context.Context, consumer kbwire.EventConsumer, categories []string) (bool, error) {
	return h.memoryService().MemoryRetainAllowed(ctx, consumer, categories)
}

func (h *Manager) SupersedeMemorySummary(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, ref kbwire.DurableSourceRef) error {
	return h.memoryService().SupersedeMemorySummary(ctx, consumer, event, ref)
}

func (h *Manager) RetainMemorySource(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, material kbwire.RetainMaterial, reserve func() (func(), error)) error {
	return h.memoryService().RetainMemorySource(ctx, consumer, event, material, reserve)
}

func (h *Manager) PollMemoryRetain(ctx context.Context, consumer kbwire.EventConsumer, r kbwire.RetainSubmitted) (string, error) {
	return h.memoryService().PollMemoryRetain(ctx, consumer, r)
}

var (
	ErrMemoryProviderAmbiguous = memoryhost.ErrMemoryProviderAmbiguous
	ErrMemoryProviderMissing   = memoryhost.ErrMemoryProviderMissing
	ErrMemoryMethodUndeclared  = memoryhost.ErrMemoryMethodUndeclared
	ErrMemoryMethodUnknown     = memoryhost.ErrMemoryMethodUnknown
	ErrMemoryResponseTooLarge  = memoryhost.ErrMemoryResponseTooLarge
	ErrMemoryResponseInvalid   = memoryhost.ErrMemoryResponseInvalid
	ErrMemoryRequestInvalid    = memoryhost.ErrMemoryRequestInvalid
)

func (h *Manager) MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	return h.memoryService().MemoryRecall(ctx, provider, params)
}

func (h *Manager) MemoryRecallWithProvider(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	return h.memoryService().MemoryRecallWithProvider(ctx, provider, params)
}

func (h *Manager) MemoryTensionBrief(ctx context.Context, provider string, params wire.MemoryTensionBriefParams) (wire.MemoryTensionBriefResult, error) {
	return h.memoryService().MemoryTensionBrief(ctx, provider, params)
}

func (h *Manager) MemoryLedgerFeedback(ctx context.Context, provider string, params wire.MemoryLedgerFeedbackParams) (wire.MemoryLedgerFeedbackResult, error) {
	return h.memoryService().MemoryLedgerFeedback(ctx, provider, params)
}
