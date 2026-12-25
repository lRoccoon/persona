package healthhost

import (
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func offlineCacheCompatRoutes() []compatRoute {
	return []compatRoute{
		{method: http.MethodGet, path: compatHealthPrefix + "/offline-cache/settings", access: compatFull},
		{method: http.MethodPut, path: compatHealthPrefix + "/offline-cache/settings", access: compatFull},
		{method: http.MethodPut, path: compatHealthPrefix + "/offline-cache/summary", access: compatFull, forwardDeviceHeaders: true},
		{method: http.MethodDelete, path: compatHealthPrefix + "/offline-cache", access: compatFull, query: []string{"credential_id"}, forwardDeviceHeaders: true},
	}
}

// copyVerifiedDeviceHeaders forwards only Hub-verified device identity headers onto a CLAIMED compat request.
// Relayed requests trust only the Hub-stripped assistantwire headers (DeviceIDHeader/DeviceNameHeader/ClientHeader).
func copyVerifiedDeviceHeaders(r *http.Request, dst http.Header) {
	_, relayed := assistantwire.HTTPRelayPrincipalFromContext(r.Context())
	deviceID := singleHeaderValue(r.Header, assistantwire.DeviceIDHeader)
	if deviceID == "" && !relayed {
		deviceID = singleHeaderValue(r.Header, extwire.HeaderDevice)
	}
	if deviceID != "" {
		dst.Set(assistantwire.DeviceIDHeader, deviceID)
		dst.Set(extwire.HeaderDevice, deviceID)
	}
	if name := singleHeaderValue(r.Header, assistantwire.DeviceNameHeader); name != "" {
		dst.Set(extwire.HeaderDeviceName, name)
	}
	if client := singleHeaderValue(r.Header, assistantwire.ClientHeader); client != "" {
		dst.Set(extwire.HeaderClient, client)
	}
}

func singleHeaderValue(h http.Header, key string) string {
	vals := h.Values(key)
	if len(vals) != 1 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}
