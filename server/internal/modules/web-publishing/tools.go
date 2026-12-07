package webpublishing

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type mcpWebPublishArgs struct {
	Action              modapi.WebPublishAction               `json:"action,omitempty"`
	Title               string                                `json:"title,omitempty"`
	Summary             string                                `json:"summary,omitempty"`
	HTML                string                                `json:"html,omitempty"`
	SourcePath          string                                `json:"source_path,omitempty"`
	Machine             string                                `json:"machine,omitempty"`
	FromView            *modapi.WebPublishFromView            `json:"from_view,omitempty"`
	TargetArtifactID    assistantwire.ArtifactID              `json:"target_artifact_id,omitempty"`
	DraftID             assistantwire.ArtifactDraftID         `json:"draft_id,omitempty"`
	NetworkLevel        modapi.WebPublishNetwork              `json:"network_level,omitempty"`
	DownloadsPolicy     assistantwire.ArtifactDownloadsPolicy `json:"downloads_policy,omitempty"`
	SuggestedExpiryDays *int                                  `json:"suggested_expiry_days,omitempty"`
	Note                string                                `json:"note,omitempty"`
}

const webPublishToolDesc = "Draft, update, list, withdraw, or unpublish public static web pages and multi-file static sites (including build output directories or zip archives) hosted on the configured publishing origin. First publishes always require owner preview and confirmation; subsequent updates from the same conversation or Agent session auto-update only if the owner explicitly opted in for that exact session and no security boundary changed. Interactive assistant conversations may also unpublish an active page they published."

var webPublishToolSchema = modapi.ToolSchema(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "action": {
      "type": "string",
      "enum": ["publish", "list", "withdraw", "unpublish"],
      "description": "Operation to perform: 'publish' (default) drafts or updates a static site, 'list' lists this owner's published sites and pending drafts, 'withdraw' cancels a pending draft, 'unpublish' takes down an active published page created from this conversation."
    },
    "title": {
      "type": "string",
      "description": "Short human-readable page title."
    },
    "summary": {
      "type": "string",
      "description": "Optional brief description shown on the owner confirmation card."
    },
    "html": {
      "type": "string",
      "description": "Inline single-page HTML content to publish as index.html. Mutually exclusive with source_path and from_view."
    },
    "source_path": {
      "type": "string",
      "description": "Path (absolute, ~/, or relative to the session working directory on the current computer) to a build output directory, .zip archive, or .html file. For path-mode multi-file sites, build assets with relative URLs (e.g. ./assets/). Mutually exclusive with html and from_view."
    },
    "machine": {
      "type": "string",
      "description": "Optional machine id or name when reading source_path from another trusted computer; defaults to the current computer."
    },
    "from_view": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "version"],
      "properties": {
        "id": { "type": "string", "description": "Live card id (view_...) in this assistant conversation." },
        "version": { "type": "integer", "minimum": 1, "description": "Displayed card version." }
      },
      "description": "Publish the HTML component from an existing live card in this assistant conversation (assistant conversations only). Mutually exclusive with html and source_path."
    },
    "target_artifact_id": {
      "type": "string",
      "description": "Existing artifact_id to update (when action='publish') or take down (when action='unpublish', interactive assistant conversations only). Auto-updates silently only when the owner enabled auto-update for this exact conversation or Agent session and no boundary changed; otherwise opens a confirmation card."
    },
    "draft_id": {
      "type": "string",
      "description": "Pending draft_id to withdraw when action is 'withdraw'."
    },
    "network_level": {
      "type": "string",
      "enum": ["offline", "standard", "open"],
      "description": "Requested outbound network policy for the published page. Defaults to the hub's configured default (usually 'standard')."
    },
    "downloads_policy": {
      "type": "string",
      "enum": ["allow", "deny"],
      "description": "Optional file-download permission for the sandboxed page."
    },
    "suggested_expiry_days": {
      "type": "integer",
      "enum": [0, 1, 7, 30],
      "description": "Suggested lifetime in days (1, 7, 30, or 0 for long-term; default 7). The owner can adjust this before confirming."
    },
    "note": {
      "type": "string",
      "description": "Short changelog note recorded on the new version."
    }
  }
}`)

func (s service) mcpTool() modapi.MCPTool {
	tool := modapi.Tool(modapi.WebPublishToolName, webPublishToolDesc, webPublishToolSchema,
		func(ctx context.Context, call modapi.ToolCall, args mcpWebPublishArgs) (modapi.ToolResult, error) {
			if s.port == nil {
				return modapi.ToolResult{}, errors.New("web publishing is unavailable")
			}
			res, err := s.port.Execute(ctx, modapi.WebPublishCaller{
				MachineID: call.Machine,
				SessionID: call.Session,
			}, modapi.WebPublishRequest{
				Action:              args.Action,
				Title:               args.Title,
				Summary:             args.Summary,
				HTML:                args.HTML,
				SourcePath:          args.SourcePath,
				Machine:             args.Machine,
				FromView:            args.FromView,
				TargetArtifactID:    args.TargetArtifactID,
				DraftID:             args.DraftID,
				NetworkLevel:        args.NetworkLevel,
				DownloadsPolicy:     args.DownloadsPolicy,
				SuggestedExpiryDays: args.SuggestedExpiryDays,
				Note:                args.Note,
			})
			if err != nil {
				return modapi.ToolResult{}, err
			}
			raw, err := json.Marshal(res)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			return modapi.ToolText(string(raw)), nil
		},
	)
	tool.Available = func(ctx context.Context) bool {
		return s.port != nil && s.port.Available(ctx)
	}
	return tool
}
