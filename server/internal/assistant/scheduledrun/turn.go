package scheduledrun

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Baseline is the transcript position captured before a scheduled send. Its zero value asks the watcher to take a
// baseline when it starts, as a rebuilt watch must.
type Baseline struct {
	lastItemID string
	ok         bool
	set        bool
}

// NewBaseline captures the newest transcript item before a send.
func NewBaseline(lastItemID string, ok bool) Baseline {
	return Baseline{lastItemID: lastItemID, ok: ok, set: true}
}

// NewConversationBaseline is the empty transcript position of a newly created conversation.
func NewConversationBaseline() Baseline { return Baseline{ok: true, set: true} }

// TransientWake is the durable wake evidence that can keep a scheduled turn watching through transient recovery.
type TransientWake struct {
	at        *time.Time
	on        string
	retiredAt time.Time
}

// NewTransientWake projects the wake fields relevant to scheduled turn watching.
func NewTransientWake(at *time.Time, on string, retiredAt time.Time) TransientWake {
	return TransientWake{at: at, on: on, retiredAt: retiredAt}
}

// TransientRetryPending reports whether conversation recovery, rather than the scheduled prompt, owns the next turn.
func TransientRetryPending(c proto.Session, transient, transientOn, workExists bool, wake TransientWake) bool {
	if c.Status == proto.StatusOffline || !c.Assistant || !transient || !transientOn {
		return false
	}
	return !workExists || wake.at != nil && wake.on == proto.WaitTransient && wake.retiredAt.IsZero()
}

// TurnHost supplies the node and in-conversation recovery evidence needed by the turn watcher.
type TurnHost interface {
	LastItem(ctx context.Context, machine, sid string) (proto.Item, bool)
	Session(ctx context.Context, machine, sid string) (proto.Session, bool)
	MidTurnTail(ctx context.Context, machine, sid string) ([]proto.Item, bool)
	TransientRetryPending(ctx context.Context, machine, sid string, c proto.Session) bool
}

// TurnWatcher waits for one scheduled turn without owning its persistence or notification effects.
type TurnWatcher struct {
	host             TurnHost
	poll             time.Duration
	rebuilt          bool
	baseline         Baseline
	turnDurationKind string
}

// NewTurnWatcher builds a watcher for one node conversation.
func NewTurnWatcher(host TurnHost, poll time.Duration, rebuilt bool, baseline Baseline, turnDurationKind string) TurnWatcher {
	return TurnWatcher{host: host, poll: poll, rebuilt: rebuilt, baseline: baseline, turnDurationKind: turnDurationKind}
}

// Wait waits until the sent turn is over. ended is false when ctx ends; ran says the turn was observed working.
func (w TurnWatcher) Wait(ctx context.Context, machine, sid string, onReady func()) (ended, ran bool) {
	before, beforeOK := w.baseline.lastItemID, w.baseline.ok
	if !w.baseline.set {
		it, ok := w.host.LastItem(ctx, machine, sid)
		before, beforeOK = it.ID, ok
	}
	if onReady != nil {
		onReady()
	}
	midTurn := func(it proto.Item, hasLast bool) bool {
		if !hasLast {
			return false
		}
		if schedulewatch.ItemShowsMidTurnWork(it) {
			return true
		}
		if !schedulewatch.IsCompactionNotice(it) {
			return false
		}
		items, ok := w.host.MidTurnTail(ctx, machine, sid)
		return ok && schedulewatch.TailShowsMidTurnWork(items, w.turnDurationKind)
	}
	idle, needsYou := 0, 0
	preIdleID := ""
	for {
		select {
		case <-ctx.Done():
			return false, ran
		case <-time.After(w.poll):
		}
		c, ok := w.host.Session(ctx, machine, sid)
		if !ok {
			continue
		}
		if w.host.TransientRetryPending(ctx, machine, sid, c) {
			ran, idle, needsYou, preIdleID = true, 0, 0, ""
			continue
		}
		if c.State == proto.StateNeedsYou {
			ran, idle, preIdleID = true, 0, ""
			// Require two consecutive polls in StateNeedsYou (matching idle >= 2) so a brief transient
			// StatusBlocked blip mid-turn does not terminate the watch and drop the state draft or round.
			if needsYou++; needsYou >= 2 {
				return true, ran
			}
			continue
		}
		needsYou = 0
		if c.Status == proto.StatusWorking || (c.State == proto.StateWorking && !c.BackgroundWorking) {
			ran, idle, preIdleID = true, 0, ""
			continue
		}
		if schedulewatch.SessionInProgress(c) {
			idle, preIdleID = 0, ""
			continue
		}
		if !ran {
			it, hasLast := w.host.LastItem(ctx, machine, sid)
			if hasLast && beforeOK && it.ID != before {
				if c.TurnError != "" || it.TurnDuration != nil || it.Kind == w.turnDurationKind {
					return true, false
				}
				if schedulewatch.ItemShowsTurnEnded(it, w.turnDurationKind) {
					if it.ID == preIdleID {
						if idle++; idle >= 2 {
							return true, false
						}
					} else {
						preIdleID, idle = it.ID, 1
					}
					continue
				}
				preIdleID, idle = "", 0
				continue
			}
			preIdleID = ""
			if w.rebuilt {
				if !schedulewatch.SessionHardStopped(c) && midTurn(it, hasLast) {
					idle = 0
					continue
				}
				if idle++; idle >= 2 {
					return true, false
				}
			} else {
				idle = 0
			}
			continue
		}
		if !schedulewatch.SessionHardStopped(c) {
			if it, hasLast := w.host.LastItem(ctx, machine, sid); midTurn(it, hasLast) {
				idle = 0
				continue
			}
		}
		if idle++; idle >= 2 {
			return true, true
		}
	}
}
