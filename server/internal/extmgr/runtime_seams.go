package extmgr

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/extension/host"
)

// RuntimeSeams is the private local runtime a module's host package contributes
// (per-run sockets, credentials and revocation). The manager calls it at the
// same process timings for every extension id; the implementation decides
// whether it serves that id. The manager itself never names the module.
//
// RevokeRun is generation-aware: a nonzero generation revokes only that run,
// so a late stop of an old process cannot erase a newer run's credential.
// Generation 0 revokes every run of the id.
//
// Withheld, PackageChanged and Drain are asked for every extension; for one the
// module does not serve they answer nil, do nothing and leave the drain to the
// manager.
//
// Start returns the writer-lease admission gate for a migratable audio socket,
// when the module provides one. ChoiceChanged ends live transcription jobs when
// the chosen contribution changes.
type RuntimeSeams interface {
	Start() (audioAdmission func() (func(), bool))
	Close()
	BindRun(id string, spec *host.Spec)
	// SandboxSockets returns the exact started bridge socket files the id may connect to.
	SandboxSockets(id string) []string
	RevokeRun(id string, generation uint64)
	// Withheld says why id's program may not run now, nil when it may.
	Withheld(id string) error
	// PackageChanged: id was installed, removed, switched or loaded. Its old
	// program has stopped and the new one has not started.
	PackageChanged(id string)
	// Drain takes over a drain request that asks for more than a drain. manager
	// is the manager the caller named; an error is the caller's mistake.
	Drain(ctx context.Context, manager string, req ExtensionDrainRequest) (report ExtensionDrainReport, handled bool, err error)
	ChoiceChanged()
	// ServeExtension is the one entry of every request, plain or WebSocket, for
	// extension id, and of every request no extension serves (id ""). It
	// answers the request itself or calls next to go on with it.
	ServeExtension(w http.ResponseWriter, r *http.Request, id string, caller host.Caller, next func(*http.Request))
}

// TranscriptionChoiceChanged is the external entry the assistant's
// exttranscribe capability calls; the module-owned runtime ends its jobs.
func (h *Manager) TranscriptionChoiceChanged() {
	if h != nil && h.opts.Runtime != nil {
		h.opts.Runtime.ChoiceChanged()
	}
}

func (h *Manager) withheld(id string) error {
	if h == nil || h.opts.Runtime == nil {
		return nil
	}
	return h.opts.Runtime.Withheld(id)
}

func (h *Manager) packageChanged(id string) {
	if h != nil && h.opts.Runtime != nil {
		h.opts.Runtime.PackageChanged(id)
	}
}

func (h *Manager) sandboxSockets(id string) []string {
	if h == nil || h.opts.Runtime == nil {
		return nil
	}
	return h.opts.Runtime.SandboxSockets(id)
}
