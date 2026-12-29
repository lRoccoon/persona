package fleetinventory

import (
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// CollectPendingCards aggregates per-session pending card counts, cards-to-read locks,
// fresh post-cutoff counts, non-blocking waiting markers, and the representative asking card for one machine.
func CollectPendingCards(
	machine, mainMachine, mainSession, cutoffMachine string,
	cutoffs map[[2]string]time.Time,
	pending []fleetstate.ActiveCardView,
	directUser func(proto.Interaction) bool,
	staleWait func(cutoff, createdAt, receivedAt time.Time) bool,
) (counts map[string]int, toRead CardsToRead, freshCounts map[string]int, waiting map[string]bool, asking map[string]proto.Interaction) {
	counts = map[string]int{}
	toRead = CardsToRead{}
	freshCounts = map[string]int{}
	waiting = map[string]bool{}
	asking = map[string]proto.Interaction{}
	for _, p := range pending {
		ix, disp, receivedAt := p.Ix(), p.Display(), p.ReceivedAt()
		if ix.MachineID != machine || machine == mainMachine && ix.SessionID == mainSession && !directUser(ix) {
			continue
		}
		if !disp.NeedsAnswer() {
			waiting[ix.SessionID] = true
			continue
		}
		counts[ix.SessionID]++
		toRead.Add(ix)
		cutoff, superseded := cutoffs[[2]string{cutoffMachine, ix.SessionID}]
		stale := superseded && staleWait(cutoff, ix.CreatedAt, receivedAt)
		if superseded && !stale {
			freshCounts[ix.SessionID]++
		}
		if stale {
			continue
		}
		if cur, ok := asking[ix.SessionID]; !ok || cur.ToolName == assistantwire.WorkCardTool {
			asking[ix.SessionID] = ix
		}
	}
	return counts, toRead, freshCounts, waiting, asking
}

// CollectReviewWorktrees returns the set of active review worktree paths on machine.
func CollectReviewWorktrees[E any](machine string, entries []E, fields func(E) (machineID, worktree string)) map[string]bool {
	out := map[string]bool{}
	for _, e := range entries {
		if mid, wt := fields(e); mid == machine && wt != "" {
			out[wt] = true
		}
	}
	return out
}

// ApplyQueuedAndUndelivered appends relayed queued messages and attaches undelivered
// copies without mutating the node's shared Queued backing array.
func ApplyQueuedAndUndelivered(row *proto.Session, queued []string, undelivered []proto.UndeliveredMessage) {
	if len(queued) > 0 {
		row.Queued = append(slices.Clip(row.Queued), queued...)
		row.QueuedRelayed = uint16(min(len(queued), math.MaxUint16))
	}
	if len(undelivered) > 0 {
		kept := slices.Clone(undelivered)
		row.Undelivered = &kept
	}
}

// FinishDecoratedRows clears expired foreground stalls and strips todo-only fields before push.
func FinishDecoratedRows(list []proto.Session, now time.Time, stallExpired func(*proto.Session, time.Time) bool) {
	for i := range list {
		if list[i].ForegroundStalledSince != 0 && stallExpired(&list[i], now) {
			list[i].ForegroundStalledSince = 0
		}
		list[i].SpawnFrom, list[i].Chat, list[i].Topic, list[i].Dispatched = "", "", "", nil
	}
}

// ApplyWaitAndBackgroundState computes unified session state with superseded-wait downgrade,
// background working/waiting projection, and logical delivery state.
func ApplyWaitAndBackgroundState(
	row *proto.Session,
	waiting, supersededWait bool,
	freshCards int,
	cutoff time.Time,
	state string,
	freshActivity func(time.Time, time.Time) bool,
	downgrade func(proto.Session, time.Time) string,
	withBackground func(string, proto.Session) (string, bool),
	logicalState func(proto.Session) string,
	bgWaiting func(proto.Session) bool,
	stalledAfterTurn func(proto.Session) bool,
	bgIsWork func(proto.Session) bool,
) (staleBlockedTerminal bool) {
	if supersededWait && freshCards == 0 && state == proto.StateNeedsYou {
		if !(row.Status == proto.StatusBlocked && freshActivity(cutoff, row.UpdatedAt)) {
			state = downgrade(*row, row.SeenAt)
			staleBlockedTerminal = row.Status == proto.StatusBlocked
		}
	}
	row.State, row.BackgroundWorking = withBackground(state, *row)
	if waiting && row.PendingInteractions == 0 && row.State == proto.StateNeedsYou {
		row.State = proto.StateWorking
	}
	row.State = logicalState(*row)
	row.BackgroundWaiting = bgWaiting(*row)
	if !row.BackgroundWorking && !stalledAfterTurn(*row) || bgIsWork(*row) {
		row.BackgroundStalledSince = 0
	}
	return staleBlockedTerminal
}
