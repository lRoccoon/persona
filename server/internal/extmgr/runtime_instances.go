package extmgr

import (
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/modapi"
)

// instance answers a module's runtime about one extension (host.Instance). It names no module: every id is asked
// through the same path, and every answer is the manager's at the time of the call.
type instance struct {
	h  *Manager
	id string
}

// Instance is extension id as the manager has it now.
func (h *Manager) Instance(id string) host.Instance { return instance{h: h, id: id} }

func (i instance) Program() host.Program {
	if i.h == nil || i.h.extensions == nil {
		return nil
	}
	if hp := i.h.extensions.get(i.id); hp != nil && hp.proc != nil {
		return hp.proc
	}
	return nil
}

func (i instance) registry() *extension.Registry {
	if i.h == nil || i.h.extensions == nil {
		return nil
	}
	i.h.extensions.mu.Lock()
	defer i.h.extensions.mu.Unlock()
	return i.h.extensions.reg
}

func (i instance) Package() *extension.Extension {
	if reg := i.registry(); reg != nil {
		return reg.SnapshotExact(i.id)
	}
	return nil
}

func (i instance) StorageKey() string {
	if reg := i.registry(); reg != nil {
		if p := reg.Snapshot(i.id); p != nil {
			return p.Record.StorageKey()
		}
	}
	return i.id
}

func (i instance) ScopeGranted(scope string) bool {
	reg := i.registry()
	return reg != nil && reg.HubScopeGranted(i.id, scope)
}

func (i instance) SignedOfficial() bool {
	p := i.Package()
	return p != nil && i.h.signedOfficialPackage(p.Record)
}

// SuppliesModule answers from the saved markets, so a start without a network knows it too.
func (i instance) SuppliesModule() bool {
	p := i.Package()
	return p != nil && slices.ContainsFunc(modapi.ExtensionModules(), func(m modapi.ExtensionModule) bool {
		return approvedModuleProvider(m, p.Record, i.h.marketSpec) && i.h.moduleProviderOn(m, p)
	})
}

// StopInstance stops id's program for good if it still is the run generation names.
func (h *Manager) StopInstance(id string, generation uint64) bool {
	if h == nil || h.extensions == nil || generation == 0 {
		return false
	}
	hp := h.extensions.get(id)
	return hp != nil && hp.proc != nil && hp.stopGeneration(generation)
}

// InstanceChanged tells the hub and the assistant that what an extension offers changed while it stayed installed.
func (h *Manager) InstanceChanged() {
	if h == nil {
		return
	}
	h.sendReport()
	if h.opts.ModuleAliasesChanged != nil {
		h.opts.ModuleAliasesChanged()
	}
	if h.opts.TranscriptionChanged != nil {
		h.opts.TranscriptionChanged() // a meeting can be transcribed only while its recorder runs
	}
}
