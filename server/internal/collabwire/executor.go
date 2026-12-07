package collabwire

import "time"

// The member executor's contract (#18605 phase 3): the group budget it enforces, and one turn as it hands it to a
// member and gets the member's answer back.

// GroupBudget bounds what a group's Agents may spend, on top of each run's own guardrails (Run.policy's
// max_auto_handoffs, max_ping_pong_per_pair and max_wall_clock_ms): hops and tokens summed over every run of the group
// in a rolling window, tokens per run, and how long one member may hold one turn. Exhausting it stops the run with
// causal_budget_exhausted; nothing is dispatched past it. Zero fields take the defaults.
type GroupBudget struct {
	MaxGroupHops    int           `json:"max_group_hops"`
	MaxGroupTokens  int           `json:"max_group_tokens"`
	MaxRunTokens    int           `json:"max_run_tokens"`
	Window          time.Duration `json:"-"`
	MaxTurnDuration time.Duration `json:"-"`
}

// Default group budget (#18605 section 2, "no free-for-all answering that burns quota").
const (
	DefaultMaxGroupHops    = 40
	DefaultMaxGroupTokens  = 200_000
	DefaultMaxRunTokens    = 32_000
	DefaultBudgetWindow    = 24 * time.Hour
	DefaultMaxTurnDuration = 10 * time.Minute
)

// NormalizedBudget fills the zero fields of b with the defaults.
func NormalizedBudget(b GroupBudget) GroupBudget {
	if b.MaxGroupHops <= 0 {
		b.MaxGroupHops = DefaultMaxGroupHops
	}
	if b.MaxGroupTokens <= 0 {
		b.MaxGroupTokens = DefaultMaxGroupTokens
	}
	if b.MaxRunTokens <= 0 {
		b.MaxRunTokens = DefaultMaxRunTokens
	}
	if b.Window <= 0 {
		b.Window = DefaultBudgetWindow
	}
	if b.MaxTurnDuration <= 0 {
		b.MaxTurnDuration = DefaultMaxTurnDuration
	}
	return b
}

// BudgetUsage is what a group has spent in its current window, and its latest run's tokens.
type BudgetUsage struct {
	WindowStart time.Time  `json:"window_start"`
	UsedHops    int        `json:"used_group_hops"`
	UsedTokens  int        `json:"used_group_tokens"`
	RunID       GroupRunID `json:"run_id,omitempty"`
	RunTokens   int        `json:"used_run_tokens"`
	GroupID     GroupID    `json:"group_id"`
}

// BudgetView is a group's budget and what it has spent, as the apps show it.
type BudgetView struct {
	GroupID         GroupID   `json:"group_id"`
	MaxGroupHops    int       `json:"max_group_hops"`
	UsedGroupHops   int       `json:"used_group_hops"`
	MaxGroupTokens  int       `json:"max_group_tokens"`
	UsedGroupTokens int       `json:"used_group_tokens"`
	MaxRunTokens    int       `json:"max_run_tokens"`
	UsedRunTokens   int       `json:"used_run_tokens"`
	WindowStart     time.Time `json:"window_start,omitzero"`
}

// TurnBudget is what a member may still spend on the turn it holds now: how long, and whether the group or run budget
// leaves room for it at all.
type TurnBudget struct {
	Allowed  bool
	Deadline time.Time
}

// TurnDispatchRequest is one turn handed to the member that holds it.
type TurnDispatchRequest struct {
	Permit  TurnPermit
	Member  GroupMember
	Context TurnContextPack
	Prompt  string
}

// TurnDispatchOutput is the member's answer to its turn. Tokens is what the turn cost when the transport knows it;
// 0 estimates it.
type TurnDispatchOutput struct {
	Text         string
	EvidenceRefs []string
	Tokens       int
}
