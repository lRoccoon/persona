package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// PlanTaskPrerequisite describes one to-do prerequisite that a planned task or to-do waits on,
// resolved at read time with its current title and completion state.
type PlanTaskPrerequisite struct {
	TodoID wireids.TodoID `json:"todo_id"`
	Title  string         `json:"title,omitempty"`
	Done   bool           `json:"done"`
}
