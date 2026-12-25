//go:build !persona_without_message_reactions && !persona_core_only

package all

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The module owns only the tool binding. The existing conversation host owns
// authorization, transcript identity and the single transactional writer.
type messageReactions struct{}

func (messageReactions) Info() modapi.Info {
	return modapi.Info{
		ID: "message-reactions", API: modapi.API, Origin: modapi.OriginBuiltin,
		Feature: "module.message-reactions", Title: "Message reactions",
		Categories: []string{"apps"}, Tier: modapi.TierAdvanced, HotReload: true,
		MCPTools: []string{modapi.MessageReactTool},
	}
}

func (messageReactions) Register(h modapi.Host) error {
	spec := prompts.Tool(modapi.MessageReactTool)
	return h.AddMCPTool(modapi.MCPTool{
		Name: spec.Name, Description: spec.Description, InputSchema: modapi.ToolSchema(spec.InputSchema),
		Run: func(_ context.Context, call modapi.ToolCall) (modapi.ToolResult, error) {
			if call.Machine == "" || call.Session == "" || call.React == nil {
				return modapi.ToolResult{}, errors.New("message reaction requires the calling conversation")
			}
			return call.React()
		},
	})
}

func init() { modules = append(modules, messageReactions{}) }
