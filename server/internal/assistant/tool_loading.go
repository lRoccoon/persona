package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// ST1/ST4 MCP tool folding adapter (#23568): policy in server/internal/toolfold, proto-aware marks and the S2
// baseline edge in server/internal/assistant/foldadapt, and setting builders in server/internal/assistant/settings.
// Explicit assistant.tool_folding=false runs the migrated legacy marks byte-identically; ST4 defaults the switch on.

func (s *Service) withToolLoading(ctx context.Context, self string, tools []proto.Tool, deferring bool) []proto.Tool {
	out, _ := s.loadToolPlan(ctx, self, tools, deferring, false, toolfold.SceneMain)
	return out
}
func (s *Service) withToolFolding(ctx context.Context, self string, scene toolfold.Scene, tools []proto.Tool, deferring bool) ([]proto.Tool, bool) {
	return s.loadToolPlan(ctx, self, tools, deferring, true, scene)
}
func (s *Service) loadToolPlan(ctx context.Context, self string, tools []proto.Tool, deferring, folding bool, scene toolfold.Scene) ([]proto.Tool, bool) {
	cfg := s.settings(ctx)
	taskKernel := cfg.tasksKernelOn()
	guide := deferring && cfg.workGuideOn() && toolSetOf(ctx) == ""
	cleanRound := guide && s.schedule().CleanRoundSession(self)
	loadAll := cfg.LoadAllTools != nil && *cfg.LoadAllTools
	deferring = deferring && !loadAll
	opts := []toolfold.Option{
		toolfold.WithDeferring(deferring), toolfold.WithLeader(deferring && s.isLeader(ctx, self)),
		toolfold.WithPageRoutine(deferring && s.isPageRoutineSession(ctx, self)), toolfold.WithGuide(guide),
		toolfold.WithCleanRound(cleanRound), toolfold.WithTaskKernel(taskKernel), toolfold.WithSettingsV2(cfg.settingsV2On()),
	}
	if folding {
		opts = append(opts, toolfold.WithFolding(true), toolfold.WithLoadAll(loadAll), toolfold.WithSizes(foldadapt.Sizes(tools)))
	}
	plan := toolfold.Decide(toolfold.NewInput(scene, foldadapt.Names(tools), opts...))
	return foldadapt.ApplyMarks(tools, plan), plan.Fold()
}
func (s *Service) toolFoldingScene(ctx context.Context, machine, session string, assistant, guest bool, tools []proto.Tool) toolfold.Scene {
	role := ""
	if assistant && !guest {
		if r, known := s.toolVisibilityRole(ctx, machine, session); known {
			role = string(r)
		}
	}
	return toolfold.ResolveScene(guest, assistant, s.asideListing(ctx, machine, session), toolSetOf(ctx), role, s.agentCallerSpace(ctx, machine, session), foldadapt.Names(tools))
}

// ToolFoldingOn applies the ST4 default-on resolution: an unset switch folds; an explicit false is the rollback.
func (s *Service) ToolFoldingOn(ctx context.Context) bool {
	return toolfold.ToolFoldingEnabled(s.settings(ctx).ToolFolding)
}
func (s *Service) ToolFoldingSensitiveMode(ctx context.Context) string {
	return toolfold.SensitiveModeOrDefault(s.settings(ctx).ToolFoldingSensitive)
}

func (s *Service) saveToolSetting(ctx context.Context, mutate func(*Settings) error) error {
	if s.store() == nil {
		return errors.New("no database on this hub")
	}
	_, err := s.updateSettings(ctx, mutate)
	if err == nil {
		s.settingsChanged(ctx)
	}
	return err
}
func (s *Service) SaveToolFolding(ctx context.Context, on bool) error {
	return s.saveToolSetting(ctx, func(v *Settings) error { v.ToolFolding = &on; return nil })
}
func (s *Service) SaveToolFoldingSensitive(ctx context.Context, mode string) error {
	return s.saveToolSetting(ctx, func(v *Settings) error { v.ToolFoldingSensitive = mode; return nil })
}
func adaptSettingsChange(summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (*ownChange, error) {
	if err != nil {
		return nil, err
	}
	if cardText == nil {
		return &ownChange{summary: summary}, nil
	}
	return &ownChange{cardText: cardText, apply: apply}, nil
}
func (s *Service) setToolFolding(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return adaptSettingsChange(settings.SetToolFolding(ctx, v, s))
}
func (s *Service) setToolFoldingSensitive(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return adaptSettingsChange(settings.SetToolFoldingSensitive(ctx, v, s))
}
func (s *Service) loadAllTools(ctx context.Context) bool {
	v := s.settings(ctx).LoadAllTools
	return v != nil && *v
}
func (s *Service) setLoadAllTools(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.loadAllTools, "assistant.load_all_tools is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_load_all_tools", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.LoadAllTools },
		"assistant.load_all_tools is %v: running conversations are sent their new tool list now, and new ones start with it "+
			"(a conversation on a computer whose Persona is older than tool refresh keeps its tools until its process restarts).")
}
