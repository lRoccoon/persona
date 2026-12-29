package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Machine toolchain profile: the on-demand read-only development toolchain and environment for a
// machine, plus allowlisted Agent CLI installation routes. Full devices only: responses name local
// executable paths and runtime capabilities, and install routes mutate local toolchains, so
// answer-only devices and extension tokens are refused before the node hears of the request.
// The root keeps machine resolution and the node RPC; this file owns registration, query parsing,
// the typed params record and response orchestration.

const (
	machineToolchainTimeout   = 20 * time.Second
	machineAgentCLITimeout    = 20 * time.Second
	agentCLIInvalidateTimeout = 3 * time.Second
)

// RegisterMachineToolchainRoutes mounts GET /api/v1/machines/{mid}/toolchain and the allowlisted
// Agent CLI install/status routes on the protected app api mux.
func RegisterMachineToolchainRoutes(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/toolchain", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineToolchain(w, r, d, call)
	}))
	mux.HandleFunc("GET /api/v1/machines/{mid}/agent-clis/install", d.WithMachine(func(w http.ResponseWriter, r *http.Request, mid string, call MachineNodeCall) {
		MachineAgentCLIStatus(w, r, d, mid, call)
	}))
	mux.HandleFunc("POST /api/v1/machines/{mid}/agent-clis/{cli}/install", d.WithMachine(func(w http.ResponseWriter, r *http.Request, mid string, call MachineNodeCall) {
		MachineAgentCLIInstall(w, r, d, mid, call)
	}))
}

// MachineToolchain answers GET .../toolchain for one resolved machine.
func MachineToolchain(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("a computer's toolchain profile needs a full device"))
		return
	}
	params := proto.MachineToolchainParams{Refresh: parseToolchainRefresh(r.URL.Query().Get("refresh"))}
	out, ok := call(w, r, proto.MethodMachineToolchain, params, machineToolchainTimeout, "", nil)
	if !ok {
		return
	}
	writeRawJSON(w, out)
}

// MachineAgentCLIInstall answers POST /api/v1/machines/{mid}/agent-clis/{cli}/install.
func MachineAgentCLIInstall(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, mid string, call MachineNodeCall) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("installing an agent CLI needs a full device"))
		return
	}
	cli := strings.ToLower(strings.TrimSpace(r.PathValue("cli")))
	if cli == "" {
		writeErr(w, http.StatusBadRequest, errors.New("missing agent CLI id"))
		return
	}
	out, ok := call(w, r, proto.MethodAgentCLIInstall, proto.AgentCLIInstallParams{CLI: cli}, machineAgentCLITimeout, "hub-machine.node_no_agent_cli_install", nil)
	if !ok {
		return
	}
	if d.Logf != nil {
		d.Logf("agent-cli install requested: machine=%s cli=%s actor=%s", mid, cli, d.Actor(r))
	}
	var st proto.AgentCLIInstallState
	if json.Unmarshal(out, &st) == nil && st.State == proto.AgentCLIStateInstalled {
		invalidateReadinessBestEffort(r.Context(), d, mid)
	}
	writeRawJSON(w, out)
}

// MachineAgentCLIStatus answers GET /api/v1/machines/{mid}/agent-clis/install.
func MachineAgentCLIStatus(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, mid string, call MachineNodeCall) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("reading agent CLI install status needs a full device"))
		return
	}
	cli := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("cli")))
	out, ok := call(w, r, proto.MethodAgentCLIStatus, proto.AgentCLIStatusParams{CLI: cli}, machineAgentCLITimeout, "hub-machine.node_no_agent_cli_install", nil)
	if !ok {
		return
	}
	if parseToolchainRefresh(r.URL.Query().Get("invalidate_if_installed")) {
		var rep proto.AgentCLIStatusReport
		if json.Unmarshal(out, &rep) == nil {
			for _, item := range rep.CLIs {
				if item.State == proto.AgentCLIStateInstalled {
					invalidateReadinessBestEffort(r.Context(), d, mid)
					break
				}
			}
		}
	}
	writeRawJSON(w, out)
}

func invalidateReadinessBestEffort(parent context.Context, d MachineOpsDeps, mid string) {
	if d.CallBus == nil || mid == "" {
		return
	}
	owner := ""
	if d.MachineOwner != nil {
		owner = d.MachineOwner(mid)
	}
	if owner == "" {
		owner = assistantwire.AssistantID
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), agentCLIInvalidateTimeout)
	defer cancel()
	if err := d.CallBus(ctx, owner, assistantwire.MethodReadinessInvalidate, assistantwire.ReadinessInvalidateParams{MachineID: assistantwire.ReadinessMachineID(mid)}, nil); err != nil && d.Logf != nil {
		d.Logf("agent-cli: readiness invalidate for %s (%s): %v", mid, owner, err)
	}
}

// parseToolchainRefresh reads the optional ?refresh=1 switch; only the explicit truthy spellings
// force a fresh probe.
func parseToolchainRefresh(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
