package collabwire

// What the manager's collaboration routes answer (internal/extmgr/collab_host.go). They are collabwire's, not
// extwire's: extwire is shared with the hub's program, which links everything extwire imports, and collabwire is not
// a package the hub may link (cmd/persona-hub TestPersonaHubDoesNotLinkTheManager). A new collaboration result goes here
// or in extmgr.

// GroupsResult answers GET /api/v1/collab/groups.
type GroupsResult struct {
	Groups []Group `json:"groups"`
}

// MemberResult answers POST /api/v1/collab/groups/{id}/members.
type MemberResult struct {
	Member GroupMember `json:"member"`
}

// RunResult answers the owner's pause, takeover and end of a collaboration group's run: the group at its new epoch, and
// the run it acted on (none when nothing was running).
type RunResult struct {
	Group Group     `json:"group"`
	Run   *GroupRun `json:"run,omitempty"`
}

// RelayResult answers POST /api/v1/collab/groups/{id}/messages/{msg}/relay: the owner's words went to the personal
// Agent (Duplicate: the same send was already made).
type RelayResult struct {
	Sent      bool `json:"sent"`
	Duplicate bool `json:"duplicate,omitempty"`
}
