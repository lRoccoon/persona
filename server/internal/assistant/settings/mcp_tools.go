package settings

import (
	"maps"

	"github.com/nwverse/persona/server/internal/toolfold"
)

// MCPToolSettings holds the effective saved preferences that affect MCP discovery.
type MCPToolSettings struct {
	toolFolding, loadAllTools, workGuide, dashboards          bool
	todosV2, ownerReplyApproval, tasksKernel, settingsV2      bool
	machine, main, mainMachine, background, backgroundMachine string
	leaders                                                   map[string]struct{}
}

// NewMCPToolSettings applies the catalog defaults and captures the roles that can affect discovery.
func NewMCPToolSettings(toolFolding, loadAllTools, workGuide, dashboards, todosV2, ownerReplyApproval *bool,
	tasksKernel, settingsV2 bool, machine, main, mainMachine, background, backgroundMachine string, leaders []string) MCPToolSettings {
	if main == "" {
		mainMachine = ""
	}
	if background == "" {
		backgroundMachine = ""
	}
	leaderSet := make(map[string]struct{}, len(leaders))
	for _, leader := range leaders {
		if leader != "" && leader != main {
			leaderSet[leader] = struct{}{}
		}
	}
	return MCPToolSettings{
		// ST4 (#23568) defaults tool_folding on for an unset switch; the change projection must use the same
		// resolution as Service.ToolFoldingOn so the default-on -> explicit-false rollback rotates the discovery cursor.
		toolFolding: toolfold.ToolFoldingEnabled(toolFolding), loadAllTools: BoolOn(loadAllTools), workGuide: workGuide == nil || *workGuide,
		dashboards: BoolOn(dashboards), todosV2: todosV2 == nil || *todosV2, ownerReplyApproval: BoolOn(ownerReplyApproval),
		tasksKernel: tasksKernel, settingsV2: settingsV2, machine: machine, main: main, mainMachine: mainMachine,
		background: background, backgroundMachine: backgroundMachine, leaders: leaderSet,
	}
}

// Changed reports whether the saved change can alter a tool list or its loading marks.
func (s MCPToolSettings) Changed(next MCPToolSettings) bool {
	return s.toolFolding != next.toolFolding || s.loadAllTools != next.loadAllTools || s.workGuide != next.workGuide ||
		s.dashboards != next.dashboards || s.todosV2 != next.todosV2 || s.ownerReplyApproval != next.ownerReplyApproval ||
		s.tasksKernel != next.tasksKernel || s.settingsV2 != next.settingsV2 || s.machine != next.machine ||
		s.main != next.main || s.mainMachine != next.mainMachine || s.background != next.background ||
		s.backgroundMachine != next.backgroundMachine || !maps.Equal(s.leaders, next.leaders)
}
