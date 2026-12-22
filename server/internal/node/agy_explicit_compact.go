package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

func agyCompactFailed(ctx context.Context, detail string) error {
	return refusal(proto.CodeCompactFailed, i18n.T(i18n.From(ctx), "assistant-start.compact_if_full_failed", i18n.Args{"detail": detail}), map[string]any{"delivered": false})
}

func (n *Node) eligibleAgyCompact(h *runtimeConn, row proto.Session) bool {
	id := row.SessionID
	return row.Capabilities != nil && row.Capabilities.IdleCompactIfFull && row.Capabilities.Send &&
		localAgyCompactionRuntime(h) && h.id() == agyRuntimeID && row.PaneID == "" &&
		!row.Assistant && !n.agyIdleAssistant(id) && !row.Compaction.Running() && n.agySessionSafeIdle(h, row)
}

// compactIdleAgyTask runs inside the delivery receipt and input lock. It owns
// only the maintenance prompt. The original send still owns the user's input.
func (n *Node) compactIdleAgyTask(ctx context.Context, h *runtimeConn, id string, gen, closeGen uint64) (bool, error) {
	row, ok := h.row(id)
	live := func() bool {
		return ctx.Err() == nil && h.closeGenOf(id) == closeGen && n.runtimes.ownsLiveAtGen(h, id, gen)
	}
	if !ok || !live() || !n.eligibleAgyCompact(h, row) {
		return false, agyCompactFailed(ctx, "a running, idle local task is required")
	}
	if !agy.PreInputDue(int(row.ContextTokens), n.agyHardLimit(row)) {
		return false, nil
	}

	// Explicit input replaces the automatic time and size thresholds only.
	now := n.agyNow()
	var limits agyIdleThresholds
	limits.Enabled, limits.ContextTokens = true, int(row.ContextTokens)
	match := n.agyIdleReady(h, row, limits, now, false)
	if match.threshold == 0 || !n.tryAcquireAgyIdleSlot() {
		return false, agyCompactFailed(ctx, "the account or session is cooling down, already compacted or busy")
	}
	match.explicit = true
	attempt, ok := n.beginAgyIdleAttempt(h, id, now, match)
	if !ok {
		n.releaseAgyIdleSlot()
		return false, agyCompactFailed(ctx, "compaction quota is unavailable")
	}
	finish := func(err error) {
		defer n.releaseAgyIdleSlot()
		n.completeAgyIdleAttempt(h, id, row.UpdatedAt, attempt, err, "explicit")
	}
	current, ok := h.row(id)
	if !ok || !live() || !n.eligibleAgyCompact(h, current) || current.Rev != row.Rev {
		err := agyCompactFailed(ctx, "the session changed during admission")
		finish(err)
		return false, err
	}
	c, err := n.startRuntimeCompactionLocked(ctx, h, id, false, true, true)
	if err != nil {
		finish(err)
		return false, agyCompactFailed(ctx, err.Error())
	}
	select {
	case <-c.done:
		err = c.result()
		finish(err)
		if err != nil {
			return false, agyCompactFailed(ctx, err.Error())
		}
		if !live() || n.hasPendingInteraction(id) || n.activeAskTable().Active(id) {
			return false, agyCompactFailed(ctx, "the session changed during compaction")
		}
		return true, nil
	case <-ctx.Done():
		// The runtime still owns the slot and quota until its terminal result.
		go func() { <-c.done; finish(c.result()) }()
		return false, agyCompactFailed(ctx, ctx.Err().Error())
	}
}
