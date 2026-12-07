package taskworkspace

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

type directionToolArgs struct {
	ID    modapi.WorkspaceDirectionID `json:"id"`
	Notes *string                     `json:"notes"`
}

type profileToolArgs struct {
	Edit *modapi.WorkspaceProfileEdit `json:"edit"`
}

func workspaceTools(config modapi.WorkspaceConfigPort, prompts modapi.PromptPort) []modapi.MCPTool {
	return []modapi.MCPTool{
		workspaceTool(prompts, "workspace_directions", func(ctx context.Context, call modapi.ToolCall, tool string, in directionToolArgs) (modapi.ToolResult, error) {
			if in.Notes != nil {
				if in.ID == "" {
					return modapi.ToolResult{}, modapi.ErrWorkspaceConfigInvalid
				}
				return toolConfigText(config.ProposeDirectionNotes(ctx, call, tool, in.ID, *in.Notes))
			}
			if in.ID != "" {
				item, err := config.Direction(ctx, in.ID)
				return toolWorkspaceResult(directionResponse{config.Manager(), item}, err)
			}
			list, err := config.Directions(ctx)
			return toolWorkspaceResult(directionsResponse{config.Manager(), list}, err)
		}),
		workspaceTool(prompts, "workspace_profiles", func(ctx context.Context, call modapi.ToolCall, tool string, in profileToolArgs) (modapi.ToolResult, error) {
			if in.Edit != nil {
				return toolConfigText(config.ProposeProfile(ctx, call, tool, *in.Edit))
			}
			return toolWorkspaceResult(config.Profile(ctx))
		}),
		workspaceTool(prompts, "workspace_attention_prefs", func(ctx context.Context, call modapi.ToolCall, tool string, in attentionEdit) (modapi.ToolResult, error) {
			if in.Minutes != nil {
				return toolConfigText(config.ProposeAttentionPrefs(ctx, call, tool, *in.Minutes))
			}
			return toolWorkspaceResult(config.AttentionPrefs(ctx))
		}),
	}
}

func workspaceTool[A any](prompts modapi.PromptPort, name string, run func(context.Context, modapi.ToolCall, string, A) (modapi.ToolResult, error)) modapi.MCPTool {
	description, schema := prompts.ToolPrompt(name)
	return modapi.Tool(name, description, schema, func(ctx context.Context, call modapi.ToolCall, args A) (modapi.ToolResult, error) {
		return run(ctx, call, name, args)
	})
}

func toolWorkspaceResult[T any](out T, err error) (modapi.ToolResult, error) {
	if err != nil {
		return modapi.ToolResult{}, err
	}
	raw, err := json.Marshal(out)
	return modapi.ToolText(string(raw)), err
}

func toolConfigText(text string, err error) (modapi.ToolResult, error) {
	return modapi.ToolText(text), err
}
