// Package machineremove removes a computer from a hub (docs/protocol/protocol.md "Removing a computer"): the order
// of a removal, and removing it from the member hubs that have it (docs/server/mesh.md "Removing a member's
// computer").
//
// The primary lists a member's computers and reaches them through it, but each one is registered on the member: in
// its hub.json or its manager's own list, with the Persona Link credentials the member issued. So the primary's
// removal asks every member that has the computer to remove it there, before it touches its own entry: left on a
// member, the computer is listed again as that member's the moment the primary's entry is gone.
//
// The hub gives the package its own parts of a removal, and the mesh, through Port.
//
//persona:layer library
package machineremove

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Method is the mesh call the primary sends a member to remove one of the member's own computers.
const Method = "machine.remove"

const viaHub = "hub"

// viaCenter is how a member's audit and log name a removal its primary asked for.
const viaCenter = "center"

// letGoWait is how long the primary waits for the member's next record, which no longer lists the computer.
var letGoWait = 3 * time.Second

// callTimeout bounds one member's removal: it revokes credentials and may ask its manager.
const callTimeout = 20 * time.Second

// Port is the hub as a removal sees it.
type Port interface {
	// HoldLinkSwitch keeps computer id from switching to Persona Link until release; a coded refusal while it switches.
	HoldLinkSwitch(ctx context.Context, id string) (release func(), err error)
	// Pending: id waits to be confirmed. Reject removes such a one; KeeperAway and NotPending read its error.
	Pending(id string) bool
	Reject(ctx context.Context, id, actor string) error
	KeeperAway(err error) bool
	NotPending(err error) bool
	// Revoke revokes id's Persona Link credentials and unused pairing codes, and says how many credentials.
	Revoke(ctx context.Context, id string) (int, error)
	// RemoveKept has the manager that keeps id let it go; kept false when none does. KeeperRefusal is how its
	// error is answered.
	RemoveKept(ctx context.Context, id string) (kept bool, err error)
	KeeperRefusal(err error) (status int, code string)
	// RemoveEntry takes id out of hub.json; found false when it was not there. ClearKept forgets an old record of
	// a manager that kept it.
	RemoveEntry(id string) (found bool, err error)
	ClearKept(ctx context.Context, id string)
	// Gone takes id out of what the hub shows now.
	Gone(id string)
	Audit(ctx context.Context, id, actor string, detail json.RawMessage)
	Logf(format string, args ...any)
	Lang() i18n.Lang
	// Refuse is the hub's coded refusal, as its routes answer one: an HTTP status, an error code, the reason.
	Refuse(status int, code string, err error) error

	// MemberPaths are machine id's paths and this hub's id, when this hub is the primary and id is a machine of its
	// own (not an id another entry absorbed, which is only that entry); nil otherwise.
	MemberPaths(id string) (self string, paths []devicewire.PathInfo)
	// Call calls method on hub hubID over the mesh. Unreachable is the hub's error for no way to a hub now.
	Call(ctx context.Context, hubID, method string, params, out any) error
	Unreachable() error
	// HubName is what hub hubID is called. Lists: its newest record lists computer machineID.
	HubName(hubID string) string
	Lists(hubID, machineID string) bool
	// Primary: this hub is a member, and hub hubID is its primary.
	Primary(hubID string) bool
}

// Remove removes computer id on behalf of actor via ("admin" | "device"). memberRestart names the member hubs that
// had it in their hub.json and run it until they restart. A refusal is the hub's coded one (Port.Refuse).
func Remove(ctx context.Context, h Port, id, actor, via string) (memberRestart []string, err error) {
	memberRestart, _, err = remove(ctx, h, id, actor, via)
	return memberRestart, err
}

// remove is Remove, for a member too (via "center": its primary asked). staged: the computer was in this hub's
// hub.json, which the hub read when it started, so the hub runs it until it restarts.
func remove(ctx context.Context, h Port, id, actor, via string) (memberRestart []string, staged bool, err error) {
	// Not while it switches (its manager runs the switch, and undoes it on failure), and no switch begins until
	// this is done.
	release, err := h.HoldLinkSwitch(ctx, id)
	if err != nil {
		return nil, false, err
	}
	defer release()
	// One waiting to be confirmed goes as rejecting it does: its pending row and place too.
	if h.Pending(id) {
		switch err := h.Reject(ctx, id, actor); {
		case err == nil:
			return nil, false, nil
		case h.KeeperAway(err):
			return nil, false, h.Refuse(http.StatusServiceUnavailable, "assistant_offline", err)
		case !h.NotPending(err): // confirmed meanwhile: removed below as one
			return nil, false, err
		}
	}
	// A member hub that has the computer too removes it first, before anything of this hub's goes: a member that
	// cannot is the refusal, with nothing changed here.
	members, restart, err := fromMembers(ctx, h, id, actor)
	if err != nil {
		return nil, false, err
	}
	// Its Persona Link goes now, before the entry: until a restart a hub.json entry is still there to connect to,
	// and a credential left under the id would let a computer added with it again back in. One that cannot be
	// revoked leaves the entry, to delete again.
	revoked, err := h.Revoke(ctx, id)
	if err != nil {
		return nil, false, err
	}
	removed := func(where string) {
		payload := map[string]any{"credentials_revoked": revoked}
		if via != "" && via != "admin" {
			payload["via"] = via
		}
		if len(members) > 0 {
			payload["members"] = members
		}
		detail, _ := json.Marshal(payload)
		h.Audit(ctx, id, actor, detail)
		h.Logf("%s: machine %q removed%s", via, id, where)
	}
	// One its manager keeps: it lets it go now.
	if kept, err := h.RemoveKept(ctx, id); kept {
		if err != nil {
			status, code := h.KeeperRefusal(err)
			return nil, false, h.Refuse(status, code, err)
		}
		removed("")
		return restart, false, nil
	}
	found, err := h.RemoveEntry(id)
	switch {
	case err != nil:
		return nil, false, err
	case found:
		h.ClearKept(ctx, id) // an old record of a manager that kept it
		removed(" from hub.json")
		return restart, true, nil
	case len(members) == 0:
		return nil, false, h.Refuse(http.StatusNotFound, "not_found", i18n.Err("hub-machine_trust.no_machine"))
	}
	// Only members had it: gone from what this hub shows now, as its manager's next report says too. One a member
	// runs until it restarts stays listed until then.
	if len(restart) == 0 {
		h.Gone(id)
	}
	removed(" from " + strings.Join(members, ", "))
	return restart, false, nil
}

// call is machine.remove's params.
type call struct {
	MachineID string `json:"machine_id"` // the member's own id for the computer
	Actor     string `json:"actor"`      // who asked the primary, for the member's audit
}

// answer is machine.remove's answer. A refusal of the member's own comes back as Code and Error, so the primary
// tells it from a call the member could not take at all.
type answer struct {
	Removed bool `json:"removed"`
	// RestartRequired: the member's hub.json had it, so the member runs it until it restarts.
	RestartRequired bool   `json:"restart_required,omitempty"`
	Code            string `json:"code,omitempty"`
	Error           string `json:"error,omitempty"`
}

// registration is one member's registration of a computer: that hub, and its id for it there.
type registration struct{ hubID, machineID string }

// registrations are the member hubs' registrations of a machine of hub self, as its paths say: the manager groups a
// computer's paths by its machine_uid, so every hub path of a machine is the same computer on a member.
func registrations(self string, paths []devicewire.PathInfo) []registration {
	var out []registration
	for _, p := range paths {
		if p.Via != viaHub || p.HubID == "" || p.HubID == self || p.ID == "" {
			continue
		}
		if r := (registration{hubID: p.HubID, machineID: p.ID}); !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// fromMembers has every member hub that has computer id remove it: names are the hubs it was removed from, restart
// those of them that run it until they restart. A member that is away, too old to take the call or that refuses
// stops the removal with a refusal naming it; what earlier members removed stays removed, and the removal is done again.
func fromMembers(ctx context.Context, h Port, id, actor string) (names, restart []string, err error) {
	self, paths := h.MemberPaths(id)
	for _, r := range registrations(self, paths) {
		name := h.HubName(r.hubID)
		var ans answer
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		err := h.Call(cctx, r.hubID, Method, call{MachineID: r.machineID, Actor: actor}, &ans)
		cancel()
		status, code, why, gone := read(name, ans, err, unreachable(err, h.Unreachable()))
		if why != nil {
			h.Logf("machines: [%s] is %q's too (its %q), which did not remove it: %v", id, name, r.machineID, why)
			return names, restart, h.Refuse(status, code, why)
		}
		switch {
		case gone && waitLetGo(ctx, h, r): // not there any more, as its record says too
			continue
		case gone: // an earlier try took it out of its hub.json (that answer was lost): it runs it until it restarts
			ans.RestartRequired = true
		}
		names = append(names, name)
		h.Logf("machines: [%s] removed from %q (its %q)", id, name, r.machineID)
		if ans.RestartRequired {
			restart = append(restart, name)
			continue
		}
		waitLetGo(ctx, h, r)
	}
	return names, restart, nil
}

// read reads member's answer to machine.remove: why nil when it removed the computer or, gone, no longer had it;
// else why the removal stops, with the status and code that answer it.
//   - 503 member_unreachable: no way to that hub now;
//   - 409 member_outdated: a hub from before machine.remove;
//   - 502 member_failed: the call failed, or the member refused (its manager away, the computer switching to Persona Link).
func read(member string, ans answer, err error, unreachable bool) (status int, code string, why error, gone bool) {
	failed := func(reason string) (int, string, error, bool) {
		return http.StatusBadGateway, "member_failed",
			i18n.Err("hub-machine_remove.member_failed", i18n.Args{"member": member, "error": reason}), false
	}
	switch {
	case err != nil && unreachable:
		return http.StatusServiceUnavailable, "member_unreachable",
			i18n.Err("hub-machine_remove.member_unreachable", i18n.Args{"member": member}), false
	case err != nil && strings.Contains(err.Error(), "unknown mesh call"):
		return http.StatusConflict, "member_outdated",
			i18n.Err("hub-machine_remove.member_outdated", i18n.Args{"member": member}), false
	case err != nil:
		return failed(err.Error())
	case ans.Removed:
		return 0, "", nil, false
	case ans.Code == "not_found":
		return 0, "", nil, true
	case ans.Error != "":
		return failed(ans.Error)
	case ans.Code != "":
		return failed(ans.Code)
	}
	return failed("no answer")
}

// waitLetGo waits, briefly, until the member's record no longer lists the computer it just removed, so the primary's
// manager does not list it once more as that member's in between; false when it still does. Without the record the
// list is right a moment later.
func waitLetGo(ctx context.Context, h Port, r registration) bool {
	deadline := time.NewTimer(letGoWait)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for h.Lists(r.hubID, r.machineID) {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-tick.C:
		}
	}
	return true
}

// unreachable: err is the hub's error for no way to a hub now, its own or a hub's on the way, which a relay carries as
// its text only.
func unreachable(err, sentinel error) bool {
	return err != nil && (errors.Is(err, sentinel) || err.Error() == sentinel.Error())
}

// Serve answers machine.remove on a member: only its primary may ask, and the computer goes as the member's own
// admin page removes it. A refusal of the removal is an answer with its code; an error is a call that failed.
func Serve(ctx context.Context, h Port, from string, params json.RawMessage) (any, error) {
	if !h.Primary(from) {
		return nil, errors.New("only this hub's primary removes its computers")
	}
	var c call
	if err := json.Unmarshal(params, &c); err != nil {
		return nil, err
	}
	if c.MachineID == "" {
		return nil, errors.New("machine.remove: machine_id is required")
	}
	actor := c.Actor
	if actor == "" {
		actor = viaCenter
	}
	_, staged, err := remove(ctx, h, c.MachineID, actor, viaCenter)
	var coded interface{ Code() string }
	switch {
	case errors.As(err, &coded):
		return answer{Code: coded.Code(), Error: i18n.Localize(err, h.Lang())}, nil
	case err != nil:
		return nil, err
	}
	return answer{Removed: true, RestartRequired: staged}, nil
}
