package ext

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
)

// NodesCall calls method on this extension's program running on machine (nodes.call,
// docs/extensions/extensions.md "Programs running on computers") and decodes the JSON answer into out.
// It requires a node section in the manifest and no extra permissions.hub scope. Errors carry
// wire.NodesErrorCode* (offline, not_running) or wire.ErrorCode* (permission_denied, unsupported).
func (h *Hub) NodesCall(ctx context.Context, machine wire.HubMachineID, method string, params, out any) error {
	var payload wire.NodesCallPayload
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		payload = wire.NodesCallPayload(raw)
	}
	return h.Call(ctx, "nodes.call", wire.NodesCallParams{
		Machine: machine,
		Method:  method,
		Params:  payload,
	}, out)
}

// IsNodeOffline reports whether err is the hub's offline refusal for a nodes.call
// (*Error or Coded carrying wire.NodesErrorCodeOffline).
func IsNodeOffline(err error) bool {
	if err == nil {
		return false
	}
	var e *Error
	if errors.As(err, &e) {
		return e != nil && e.Code == wire.NodesErrorCodeOffline
	}
	var c Coded
	if errors.As(err, &c) && c != nil {
		code, _ := c.WireError()
		return code == wire.NodesErrorCodeOffline
	}
	return false
}
