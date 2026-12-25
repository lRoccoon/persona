package toolscope

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type toolVisibilitySetting struct {
	ToolVisibility *assistantwire.ToolVisibilityPolicies `json:"tool_visibility"`
}

// VisibilityRoutes serves the owner-only discovery and call policies.
// The manager retains the policy cache, mutation lock and node invalidation.
func VisibilityRoutes(handle func(string, http.HandlerFunc), read func(context.Context) (*assistantwire.ToolVisibilityPolicies, bool),
	save func(context.Context, *assistantwire.ToolVisibilityPolicies) error, logf func(string, ...any)) {
	handle("GET "+assistantwire.ToolVisibilityRoute, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-tool_visibility.owner_only"))
			return
		}
		policy, ok := read(r.Context())
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-tool_visibility.unavailable"))
			return
		}
		apierr.WriteJSON(w, toolVisibilitySetting{ToolVisibility: policy})
	})
	handle("PUT "+assistantwire.ToolVisibilityRoute, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-tool_visibility.owner_only"))
			return
		}
		policy, invalid, err := foldadapt.DecodeVisibilityRequest(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if invalid {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-tool_visibility.invalid"))
			return
		}
		if err := save(r.Context(), policy); err != nil {
			logf("mcp visibility: save: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-tool_visibility.unavailable"))
			return
		}
		apierr.WriteJSON(w, toolVisibilitySetting{ToolVisibility: policy})
	})
}
