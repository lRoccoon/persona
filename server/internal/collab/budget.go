package collab

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// budgetLedger is a Store that keeps budget usage durably (MemoryStore does); others keep it in the engine's memory.
type budgetLedger interface {
	GetBudgetUsage(ctx context.Context, groupID collabwire.GroupID) (collabwire.BudgetUsage, bool, error)
	PutBudgetUsage(ctx context.Context, u collabwire.BudgetUsage) error
}

// WithGroupBudget sets the group budget every group of the engine has.
func WithGroupBudget(b collabwire.GroupBudget) EngineOption {
	return func(e *Engine) { e.budget = collabwire.NormalizedBudget(b) }
}

// EstimateTokens is a cheap token estimate for text the engine does not see a model count for: about four bytes a
// token, at least one for non-empty text.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	return max(1, len(text)/4)
}

func (e *Engine) budgetUsageLocked(ctx context.Context, groupID collabwire.GroupID, now time.Time) (collabwire.BudgetUsage, error) {
	var u collabwire.BudgetUsage
	var found bool
	if bl, ok := e.store.(budgetLedger); ok {
		var err error
		if u, found, err = bl.GetBudgetUsage(ctx, groupID); err != nil {
			return collabwire.BudgetUsage{}, err
		}
	} else {
		u, found = e.budgetUsage[groupID]
	}
	if !found || now.Sub(u.WindowStart) >= e.budget.Window {
		u = collabwire.BudgetUsage{GroupID: groupID, WindowStart: now, RunID: u.RunID, RunTokens: u.RunTokens}
	}
	u.GroupID = groupID
	return u, nil
}

func (e *Engine) putBudgetUsageLocked(ctx context.Context, u collabwire.BudgetUsage) error {
	if bl, ok := e.store.(budgetLedger); ok {
		return bl.PutBudgetUsage(ctx, u)
	}
	if e.budgetUsage == nil {
		e.budgetUsage = map[collabwire.GroupID]collabwire.BudgetUsage{}
	}
	e.budgetUsage[u.GroupID] = u
	return nil
}

// budgetExceeded says whether u is over the group or run budget.
func (e *Engine) budgetExceeded(u collabwire.BudgetUsage) bool {
	return u.UsedHops > e.budget.MaxGroupHops || u.UsedTokens > e.budget.MaxGroupTokens || u.RunTokens > e.budget.MaxRunTokens
}

// chargeBudgetLocked adds one hop and tokens for runID and says whether the group or run is now over budget.
func (e *Engine) chargeBudgetLocked(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, tokens int, now time.Time) (bool, error) {
	u, err := e.budgetUsageLocked(ctx, groupID, now)
	if err != nil {
		return false, err
	}
	if u.RunID != runID {
		u.RunID, u.RunTokens = runID, 0
	}
	u.UsedHops++
	u.UsedTokens += max(0, tokens)
	u.RunTokens += max(0, tokens)
	if err := e.putBudgetUsageLocked(ctx, u); err != nil {
		return false, err
	}
	return e.budgetExceeded(u), nil
}

// TurnBudgetFor says whether permit's turn may be dispatched and by when its answer is due: the earliest of the
// permit's own expiry (the run's max_wall_clock_ms) and the group budget's per-turn time limit.
func (e *Engine) TurnBudgetFor(ctx context.Context, permit collabwire.TurnPermit) (collabwire.TurnBudget, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	u, err := e.budgetUsageLocked(ctx, permit.GroupID, now)
	if err != nil {
		return collabwire.TurnBudget{}, err
	}
	if u.RunID != permit.RunID {
		u.RunTokens = 0
	}
	deadline := now.Add(e.budget.MaxTurnDuration)
	if !permit.ExpiresAt.IsZero() && permit.ExpiresAt.Before(deadline) {
		deadline = permit.ExpiresAt
	}
	allowed := u.UsedHops < e.budget.MaxGroupHops && u.UsedTokens < e.budget.MaxGroupTokens && u.RunTokens < e.budget.MaxRunTokens
	return collabwire.TurnBudget{Allowed: allowed, Deadline: deadline}, nil
}

// Budget is a group's budget and what it has spent in the current window.
func (e *Engine) Budget(ctx context.Context, groupID collabwire.GroupID) (collabwire.BudgetView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, err := e.budgetUsageLocked(ctx, groupID, e.now())
	if err != nil {
		return collabwire.BudgetView{}, err
	}
	g, ok, err := e.store.GetGroup(ctx, groupID)
	if err != nil {
		return collabwire.BudgetView{}, err
	}
	runTokens := u.RunTokens
	if !ok || g.ActiveRunID == "" || g.ActiveRunID != u.RunID {
		runTokens = 0
	}
	return collabwire.BudgetView{GroupID: groupID, MaxGroupHops: e.budget.MaxGroupHops, UsedGroupHops: u.UsedHops,
		MaxGroupTokens: e.budget.MaxGroupTokens, UsedGroupTokens: u.UsedTokens, MaxRunTokens: e.budget.MaxRunTokens,
		UsedRunTokens: runTokens, WindowStart: u.WindowStart}, nil
}
