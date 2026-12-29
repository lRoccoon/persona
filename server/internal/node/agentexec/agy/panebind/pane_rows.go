package panebind

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

const (
	agentName   = "agy"
	herdrSource = "herdr:antigravity_cli"
)

// ReportedConversation is the conversation the host names for an Antigravity row, "" for none.
func ReportedConversation(a host.Agent) string {
	s := a.AgentSession
	if a.Agent == agentName && s != nil && (s.Source == herdrSource || s.Source == PresenceSource) &&
		s.Agent == agentName && s.Kind == "id" && presenceUUIDRe.MatchString(s.Value) {
		return s.Value
	}
	return ""
}

// PaneRow is the row a as the pane book takes it.
func PaneRow(a host.Agent) panes.AgyRow { return panes.NewAgyRow(a.PaneID, ReportedConversation(a)) }

// PaneRows are those of agents that are Antigravity's.
func PaneRows(agents []host.Agent) []panes.AgyRow {
	var rows []panes.AgyRow
	for _, a := range agents {
		if a.Agent == agentName {
			rows = append(rows, PaneRow(a))
		}
	}
	return rows
}
