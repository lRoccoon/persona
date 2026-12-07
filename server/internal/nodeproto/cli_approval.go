package nodeproto

// CLIInvocation carries actual argv, not shell source. The lease supplies the session.
type CLIInvocation struct {
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
}

// CLIApproval permits one invocation through the shim, not direct API access.
type CLIApproval struct {
	Allow  bool     `json:"allow"`
	Reason string   `json:"reason,omitempty"`
	Bin    string   `json:"bin,omitempty"`
	Prefix []string `json:"prefix,omitempty"`
}
