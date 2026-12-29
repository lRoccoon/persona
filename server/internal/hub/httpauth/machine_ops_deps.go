package httpauth

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineNodeCall is the root's callNode bound to one resolved machine. The root keeps machine
// lookup, the machine response-writer label and the node RPC/error mapping; this port carries the
// resolved machine without naming the root's unexported *Machine type.
type MachineNodeCall = machineNodeCall

type machineNodeCall func(
	w http.ResponseWriter,
	r *http.Request,
	method string,
	params any,
	timeout time.Duration,
	outdated string,
	args i18n.Args,
	handle ...func(error) bool,
) (json.RawMessage, bool)

// MachineOpsDeps binds the machine operation and machine-list routes (ports, processes,
// process kill, storage and the app machine list) to the hub root. The root supplies every
// collaborator as a narrow function port. Exported alias over the unexported record keeps the
// application layer at zero app-exported-record growth.
type MachineOpsDeps = machineOpsDeps

type machineOpsDeps struct {
	// FullDevice reports whether the request principal is a signed-in full device (roleFull).
	FullDevice func(r *http.Request) bool
	// Actor is the credential id the audit log line records (an empty principal id for the master token).
	Actor func(r *http.Request) string
	// WithMachine runs fn after the root's unknown-machine, conversation-deleted and response-writer
	// preparation, passing the canonical machine id and a node-call port bound to that machine.
	WithMachine func(fn func(w http.ResponseWriter, r *http.Request, machineID string, call MachineNodeCall)) http.HandlerFunc
	// Logf writes the hub request log line after a successful process kill.
	Logf func(format string, args ...any)

	// CallBus invokes a bus RPC on a connected manager (used by machine routes for best-effort
	// cache invalidation after local mutations such as Agent CLI installation).
	CallBus func(ctx context.Context, managerID, method string, params, out any) error

	// GET /api/v1/machines projection. MachineList builds the fleet cards; ExtensionManager reports the
	// extension token's manager (empty for other credentials); MachineOwner is the manager carrying a machine;
	// RequestLang and LocalizedMachines localize the cards at the last boundary.
	MachineList       func() []proto.Machine
	ExtensionManager  func(r *http.Request) string
	MachineOwner      func(mid string) string
	RequestLang       func(r *http.Request) i18n.Lang
	LocalizedMachines func(l i18n.Lang, machines []proto.Machine) []proto.Machine
}

// writeRawJSON frames a node payload verbatim: the hub copies the node's JSON bytes without
// re-encoding, keeping the exact key order and numbers the node sent.
func writeRawJSON(w http.ResponseWriter, out json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}
