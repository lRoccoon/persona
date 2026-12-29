package proto

import "time"

const (
	// MethodAgentCLIInstall starts (or joins) an allowlisted background installation
	// for one supported agent CLI on a node.
	MethodAgentCLIInstall = "machine.agent_cli.install"
	// MethodAgentCLIStatus reports the current installation status of allowlisted
	// agent CLIs on a node.
	MethodAgentCLIStatus = "machine.agent_cli.status"

	AgentCLIStateIdle       = "idle"
	AgentCLIStateInstalling = "installing"
	AgentCLIStateInstalled  = "installed"
	AgentCLIStateFailed     = "failed"
)

// AgentCLIInstallParams requests installing one allowlisted agent CLI on a node.
type AgentCLIInstallParams struct {
	CLI string `json:"cli"`
}

// AgentCLIStatusParams optionally filters a status query to one allowlisted CLI.
type AgentCLIStatusParams struct {
	CLI string `json:"cli,omitempty"`
}

// AgentCLIInstallState describes the current or last install attempt for one allowlisted CLI.
type AgentCLIInstallState struct {
	CLI        string     `json:"cli"`
	State      string     `json:"state"` // "idle" | "installing" | "installed" | "failed"
	Step       string     `json:"step,omitempty"`
	Version    string     `json:"version,omitempty"`
	Path       string     `json:"path,omitempty"`
	Error      string     `json:"error,omitempty"`
	Output     string     `json:"output,omitempty"`
	Method     string     `json:"method,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// AgentCLIStatusReport lists install states for supported agent CLIs on a node.
type AgentCLIStatusReport struct {
	Supported []string               `json:"supported"`
	CLIs      []AgentCLIInstallState `json:"clis"`
}
