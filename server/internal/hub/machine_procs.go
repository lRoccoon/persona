package hub

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Listening port inspection and confirmation-gated process management (#12352). The HTTP
// mechanics (route registration, query/body validation, typed records, response orchestration
// and node error mapping) live in hub/httpauth behind MachineOpsDeps; the root keeps machine
// resolution and the node RPC. All routes require a full authenticated user device (Web/App);
// extension tokens, answer-only devices, and link tokens are refused before the node hears of
// the request. No default MCP tools are exposed for these routes.

func (h *Hub) machineProcRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineProcRoutes(api, h.machineOpsDeps())
}

// handleMachinePorts is the white-box seam machine_procs_test.go calls through withMachine.
func (h *Hub) handleMachinePorts(w http.ResponseWriter, r *http.Request, m *Machine) {
	httpauth.MachinePorts(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
}

// handleMachineProcesses is the white-box seam machine_procs_test.go calls through withMachine.
func (h *Hub) handleMachineProcesses(w http.ResponseWriter, r *http.Request, m *Machine) {
	httpauth.MachineProcesses(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
}

// handleMachineProcessKill is the white-box seam machine_procs_test.go calls through withMachine.
func (h *Hub) handleMachineProcessKill(w http.ResponseWriter, r *http.Request, m *Machine) {
	httpauth.MachineProcessKill(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
}

// machineNodeCall binds callNode to the machine withMachine resolved.
func (h *Hub) machineNodeCall(m *Machine) httpauth.MachineNodeCall {
	return func(w http.ResponseWriter, r *http.Request, method string, params any, timeout time.Duration, outdated string, args i18n.Args, handle ...func(error) bool) (json.RawMessage, bool) {
		return h.callNode(w, r, m, method, params, timeout, outdated, args, handle...)
	}
}

// machineOpsDeps is the root adapter for the machine operation and list routes in httpauth.
func (h *Hub) machineOpsDeps() httpauth.MachineOpsDeps {
	return httpauth.MachineOpsDeps{
		FullDevice: func(r *http.Request) bool { return principalOf(r.Context()).Role == roleFull },
		Actor:      func(r *http.Request) string { return principalOf(r.Context()).ID },
		WithMachine: func(fn func(http.ResponseWriter, *http.Request, string, httpauth.MachineNodeCall)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) { fn(w, r, m.cfg.ID, h.machineNodeCall(m)) })
		},
		Logf:              h.logf,
		CallBus:           h.callBus,
		MachineList:       h.machineList,
		ExtensionManager:  extensionManager,
		MachineOwner:      h.machineOwner,
		RequestLang:       h.requestLang,
		LocalizedMachines: localizedMachines,
	}
}
