package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Removing a computer (docs/protocol/protocol.md "Removing a computer"): the admin page (DELETE /api/v1/admin/machines/{id})
// and a signed-in full device (DELETE /api/v1/machines/{id}) share one removal, internal/hub/machineremove: member hubs
// that have the computer remove it first, its credentials are revoked, then its entry goes (hub.json: after a restart).
const featureMachineRemove = "machine_remove"

// mayRemoveMachine: whether a computer may be removed by p's request (a signed-in full device, not a pairing stand-in,
// or the master token), matching confirm / reject / rename.
func mayRemoveMachine(p principal) bool { return mayTrust(p) }

// serveMachineRemove removes r's computer for actor via ("admin" | "device"), and answers what waits for a restart.
func (h *Hub) serveMachineRemove(w http.ResponseWriter, r *http.Request, actor, via string) {
	members, err := machineremove.Remove(r.Context(), removePort{h}, r.PathValue("id"), actor, via)
	if err != nil {
		writeAddMachineErr(w, err)
		return
	}
	out := map[string]any{"ok": true, "restart": h.pendingRestart(h.requestLang(r))}
	if len(members) > 0 {
		out["member_restart"] = members
	}
	writeJSON(w, out)
}

// machineRemoveRoutes: a signed-in full device removes a computer (the apps' machine details).
func (h *Hub) machineRemoveRoutes(api *http.ServeMux) {
	api.HandleFunc("DELETE /api/v1/machines/{id}", func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r.Context())
		if !mayRemoveMachine(p) {
			writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_remove.forbidden"))
			return
		}
		h.serveMachineRemove(w, r, trustActor(p), "device")
	})
}

// removePort is the hub as a removal sees it (machineremove.Port): its own parts of one, and the mesh.
type removePort struct{ *Hub }

func (p removePort) HoldLinkSwitch(ctx context.Context, id string) (func(), error) {
	return p.holdLinkSwitch(ctx, id)
}
func (p removePort) Pending(id string) bool { return p.machinePending(id) }
func (p removePort) Reject(ctx context.Context, id, actor string) error {
	return p.rejectMachine(ctx, id, actor, "remove")
}
func (p removePort) KeeperAway(err error) bool { return errors.Is(err, errKeeperAway) }
func (p removePort) NotPending(err error) bool { return errors.Is(err, errNotPending) }
func (p removePort) Revoke(ctx context.Context, id string) (int, error) {
	return p.revokeComputer(ctx, id)
}
func (p removePort) RemoveKept(ctx context.Context, id string) (bool, error) {
	return p.removeKeptMachine(ctx, id)
}
func (p removePort) KeeperRefusal(err error) (int, string)    { return keeperErr(err) }
func (p removePort) RemoveEntry(id string) (bool, error)      { return removeMachineEntry(p.cfg.dir, id) }
func (p removePort) ClearKept(ctx context.Context, id string) { p.clearKept(ctx, id) }
func (p removePort) Gone(id string)                           { p.machineGone(id) }
func (p removePort) Audit(ctx context.Context, id, actor string, detail json.RawMessage) {
	p.machineAudit(ctx, id, "remove", actor, detail)
}
func (p removePort) Logf(format string, args ...any) { p.logf(format, args...) }
func (p removePort) Lang() i18n.Lang                 { return p.userLang() }
func (p removePort) Refuse(status int, code string, err error) error {
	return refuseAdd(status, code, err)
}
func (p removePort) MemberPaths(id string) (string, []pathInfo) {
	if m := p.localMachine(id); p.isCenter() && m != nil && m.cfg.ID == id {
		return p.hubID(), p.pathInfos(m)
	}
	return "", nil
}
func (p removePort) Call(ctx context.Context, hubID, method string, params, out any) error {
	return p.meshCall(ctx, hubID, method, params, out)
}
func (p removePort) Unreachable(err error) bool  { return errors.Is(err, errHubUnreachable) }
func (p removePort) HubName(hubID string) string { return cmp.Or(p.hubNameOf(hubID), shortID(hubID)) }
func (p removePort) Lists(hubID, machineID string) bool {
	rec := p.recordOf(hubID)
	return rec != nil && slices.ContainsFunc(rec.Machines, func(rm recMachine) bool { return rm.ID == machineID })
}
func (p removePort) Primary(hubID string) bool { return !p.isCenter() && hubID == p.centerID() }
