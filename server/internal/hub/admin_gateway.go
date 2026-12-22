package hub

import (
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// Container-gateway parsing lives in hub/httpauth/admin_gateway.go. The root keeps the h.admin.gateways seam
// binding and the Hub method the ingress/gate call sites use. The old lowercase pure wrappers were zero-call
// after the fixture-free gateway test converged into httpauth (phase 2a, #34788).

func (h *Hub) adminGateway(ip netip.Addr) bool {
	if h.admin.gateways != nil {
		return slices.Contains(h.admin.gateways(), ip.Unmap().WithZone(""))
	}
	return httpauth.ContainerGateway(ip, nil)
}

// Network page + public/access edits moved to hub/httpauth/admin_handlers_network.go. The root keeps the exact route
// literals, the generic slice/CIDR helpers other root files use, and the machine-network diagnostic wrapper (which
// stays Hub-coupled through withMachine/callNode).

func nonNilSlice[T any](s []T) []T { return httpauth.NonNilSlice(s) }

func cidrStrings(cidrs []netip.Prefix) []string { return httpauth.CIDRStrings(cidrs) }

type networkField = httpauth.NetworkField

func editNetworkSection(o *jsonObject, section string, fields []networkField) error {
	return httpauth.EditNetworkSection(o, section, fields)
}

func (h *Hub) adminNetworkRoutes(mux *http.ServeMux) {
	a := h.adminCore()
	mux.HandleFunc("GET /api/v1/admin/network", a.HandleNetwork)
	mux.HandleFunc("PUT /api/v1/admin/network/access", a.HandleNetworkAccess)
	mux.HandleFunc("PUT /api/v1/admin/network/public", a.HandleNetworkPublic)
}

const machineNetworkTimeout = 15 * time.Second

// Full devices may request diagnostics. The node always receives empty probe parameters.
func (h *Hub) machineNetwork() http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		if principalOf(r.Context()).Role != roleFull {
			writeErr(w, http.StatusForbidden, errors.New("machine network diagnostics require a full device"))
			return
		}
		if out, ok := h.callNode(w, r, m, proto.MethodMachineNetwork, proto.MachineNetworkParams{}, machineNetworkTimeout, "", nil); ok {
			writeRawJSON(w, out)
		}
	})
}

func (h *Hub) machineNetworkRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/machines/{mid}/network", h.machineNetwork())
}
