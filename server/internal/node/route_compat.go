package node

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// The legacy single-route form carries no epoch. Malformed leases are refused before dispatch.
func (n *Node) admitSession(ctx context.Context, id string, params json.RawMessage) (context.Context, error) {
	if n.logical != nil && !n.logical.Current() {
		return ctx, context.Canceled
	}
	var p struct {
		Route proto.SessionRouteRef   `json:"route"`
		Epoch proto.SessionRouteEpoch `json:"route_epoch"`
	}
	if bytes.Contains(params, []byte(`"route_epoch"`)) && json.Unmarshal(params, &p) != nil {
		return ctx, sessionexec.StaleRoute("", "", proto.SessionRouteRef{})
	}
	if p.Epoch == "" && n.logical == nil {
		return ctx, nil
	}
	a, err := n.execution().Routes().Admit(id, p.Route, p.Epoch)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, admissionKey{}, a.On(n.logical)), nil
}

// cleanRuntimeRouteParams strips the manager's `route` and `route_epoch` fields before forwarding to an external
// runtime and rewrites `session_id` when the leased runtime knows the session under targetSID.
func cleanRuntimeRouteParams(params json.RawMessage, targetSID string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(params, &m) != nil || m == nil {
		return params
	}
	delete(m, "route")
	delete(m, "route_epoch")
	if targetSID != "" {
		m["session_id"], _ = json.Marshal(targetSID)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return params
	}
	return raw
}
