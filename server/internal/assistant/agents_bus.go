package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
)

// agentRequest answers the hub's calls of the Agents business (assistantwire/agents.go) with s.
func (b *BusHub) agentRequest(ctx context.Context, s *Service, method string, decode func(any) error) (any, error) {
	switch method {
	case assistantwire.MethodAgentStartParams:
		var p AgentStartParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		ctx, note := models.WithLauncherNote(ctx)
		params, err := s.AgentStartParams(ctx, p)
		if err != nil {
			return nil, err
		}
		if *note != "" {
			return map[string]any{"params": params, "launcher_note": *note}, nil
		}
		return map[string]any{"params": params}, nil
	case assistantwire.MethodAgentResumeParams:
		var p AgentResumeParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		params, err := s.AgentResumeParams(ctx, p)
		if err != nil {
			return nil, err
		}
		return map[string]any{"params": params}, nil
	case assistantwire.MethodAgentManualTitle:
		return handleBusRequest(ctx, assistantwire.AgentManualTitleMethod, decode, func(ctx context.Context, p assistantwire.SessionRef) (assistantwire.AgentManualTitleResult, error) {
			return assistantwire.AgentManualTitleResult{Title: s.agentManualTitle(ctx, p)}, nil
		})
	case assistantwire.MethodAgentExternalOrigin:
		return handleBusRequest(ctx, assistantwire.AgentExternalOriginMethod, decode, func(ctx context.Context, p assistantwire.AgentExternalOriginParams) (buswire.None, error) {
			return buswire.None{}, s.recordExternalAgentOrigin(ctx, p)
		})
	default: // MethodAgentTabName
		return handleBusRequest(ctx, assistantwire.AgentTabNameMethod, decode, func(ctx context.Context, p assistantwire.AgentTabNameParams) (assistantwire.AgentTabNameResult, error) {
			return assistantwire.AgentTabNameResult{Name: s.tabName(ctx, p.Prompt)}, nil
		})
	}
}
