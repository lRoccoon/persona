package convpins

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/db"
)

// ErrDirectionClaimStale is returned by editDirChecked when a candidate to-do ceased to satisfy direction claim or
// clear preconditions before the to-do write lock was acquired.
var ErrDirectionClaimStale = errors.New("direction to-do edit preconditions changed")

// DirectionTodoOps wires the assistant root's to-do reads and writes into direction lifecycle transitions.
type DirectionTodoOps struct {
	ensureLoaded   func(context.Context) error
	isLeader       func(context.Context, string) bool
	candidates     func() []tododir.ClaimCandidate
	clearable      func(string) []string
	stillClear     func(string, string) bool
	editDirChecked func(context.Context, string, db.TodoEdit, func() error) error
	syncWriters    func()
	afterClaim     func(context.Context, string, []string)
	logf           func(string, ...any)
}

// NewDirectionTodoOps constructs DirectionTodoOps without exposing mutable record fields.
func NewDirectionTodoOps(
	ensureLoaded func(context.Context) error,
	isLeader func(context.Context, string) bool,
	candidates func() []tododir.ClaimCandidate,
	clearable func(string) []string,
	stillClear func(string, string) bool,
	editDirChecked func(context.Context, string, db.TodoEdit, func() error) error,
	logf func(string, ...any),
) DirectionTodoOps {
	return DirectionTodoOps{
		ensureLoaded:   ensureLoaded,
		isLeader:       isLeader,
		candidates:     candidates,
		clearable:      clearable,
		stillClear:     stillClear,
		editDirChecked: editDirChecked,
		logf:           logf,
	}
}

// WithSyncWriters attaches a barrier invoked before snapshotting claim candidates during a live promotion
// (loaded == false) so in-flight to-do creations that checked isLeader before promotion commit to memory first.
func (o DirectionTodoOps) WithSyncWriters(fn func()) DirectionTodoOps {
	o.syncWriters = fn
	return o
}

// WithAfterClaim attaches an optional post-claim hook invoked with the direction id and claimed to-do IDs.
func (o DirectionTodoOps) WithAfterClaim(fn func(context.Context, string, []string)) DirectionTodoOps {
	o.afterClaim = fn
	return o
}

// HandBackDirectionTasks transfers an ended direction's open supervised tasks to main and clears labels on its
// unsupervised tasks.
func HandBackDirectionTasks[T any](
	ctx context.Context,
	id, shortID, main string,
	leaders []string,
	checkTarget func(context.Context, string) error,
	openSupervised func(context.Context, string) []T,
	taskID func(T) string,
	transfer func(context.Context, string, string, string) (bool, error),
	ops DirectionTodoOps,
) int {
	if id == "" || main == "" || id == main || slicesContains(leaders, id) {
		return 0
	}
	if err := checkTarget(ctx, main); err != nil {
		ops.logf("direction %s ended: its open tasks keep it as supervisor: %v", shortID, err)
		ClearEndedDirectionLabels(ctx, id, shortID, ops)
		return 0
	}
	if err := ops.ensureLoaded(ctx); err != nil {
		ops.logf("direction %s ended: its open tasks keep it as supervisor, the to-dos could not be read: %v", shortID, err)
		return 0
	}
	moved := 0
	for _, t := range openSupervised(ctx, id) {
		tid := taskID(t)
		ok, err := transfer(ctx, tid, main, id)
		if err != nil {
			ops.logf("direction %s ended: task %s keeps it as supervisor: %v (Move to moves it)", shortID, tid, err)
		} else if ok {
			moved++
		}
	}
	if moved > 0 {
		ops.logf("direction %s ended: %d open tasks are supervised by the main conversation now", shortID, moved)
	}
	ClearEndedDirectionLabels(ctx, id, shortID, ops)
	return moved
}

// ClearEndedDirectionLabels clears explicit direction_id labels left on open unsupervised to-dos after a direction ends.
func ClearEndedDirectionLabels(ctx context.Context, id, shortID string, ops DirectionTodoOps) {
	if ops.ensureLoaded(ctx) != nil {
		return
	}
	none := ""
	for _, tid := range ops.clearable(id) {
		err := ops.editDirChecked(ctx, tid, db.TodoEdit{DirectionID: &none}, func() error {
			if !ops.stillClear(tid, id) {
				return ErrDirectionClaimStale
			}
			return nil
		})
		if err != nil && !errors.Is(err, ErrDirectionClaimStale) {
			ops.logf("direction %s ended: to-do %s keeps its label: %v", shortID, tid, err)
		}
	}
}

// ClaimPromotedDirectionTodos assigns direction_id = id to unassigned open to-dos belonging to conversation id
// when promoted to a direction (promotedAt zero) or during startup reconciliation (promotedAt non-zero).
func ClaimPromotedDirectionTodos(ctx context.Context, id, shortID string, previouslyEndedAt, promotedAt time.Time, loaded bool, ops DirectionTodoOps) int {
	if id == "" || !ops.isLeader(ctx, id) {
		return 0
	}
	if !loaded {
		if err := ops.ensureLoaded(ctx); err != nil {
			ops.logf("direction %s promoted: open to-dos could not be read: %v", shortID, err)
			return 0
		}
		if ops.syncWriters != nil {
			ops.syncWriters()
		}
	}
	var endedNS, promotedNS int64
	if !previouslyEndedAt.IsZero() {
		endedNS = previouslyEndedAt.UnixNano()
	}
	if !promotedAt.IsZero() {
		promotedNS = promotedAt.UnixNano()
	}
	ids := tododir.ClaimPromotedDirectionIDs(id, ops.candidates(), endedNS, promotedNS)
	if len(ids) == 0 {
		return 0
	}
	var claimedIDs []string
	dir := id
	for _, tid := range ids {
		err := ops.editDirChecked(ctx, tid, db.TodoEdit{DirectionID: &dir}, func() error {
			if !ops.isLeader(ctx, id) || !tododir.CanClaimPromotedDirection(id, tid, ops.candidates(), endedNS, promotedNS) {
				return ErrDirectionClaimStale
			}
			return nil
		})
		if err != nil {
			if !errors.Is(err, ErrDirectionClaimStale) {
				ops.logf("direction %s promoted: to-do %s kept unassigned direction: %v", shortID, tid, err)
			}
			continue
		}
		claimedIDs = append(claimedIDs, tid)
	}
	if len(claimedIDs) > 0 {
		ops.logf("direction %s promoted: claimed %d open to-do(s)", shortID, len(claimedIDs))
		if ops.afterClaim != nil {
			ops.afterClaim(ctx, id, claimedIDs)
		}
	}
	return len(claimedIDs)
}

// BackfillPromotedDirectionTodos reconciles pre-existing stranded open to-dos for already-active directions on to-do load,
// fencing by each direction's promotion timestamp and prior end timestamp (when reopened) so post-promotion manual
// direction_id clears and ended-direction detachments are preserved across restarts.
func BackfillPromotedDirectionTodos(
	ctx context.Context,
	mainID string,
	leaders []string,
	shortID func(string) string,
	fences func(context.Context, string) (promotedAt, previouslyEndedAt time.Time, ok bool),
	ops DirectionTodoOps,
) {
	for _, id := range leaders {
		if id == "" || id == mainID {
			continue
		}
		at, prevEnded, ok := fences(ctx, id)
		if !ok || at.IsZero() {
			continue
		}
		ClaimPromotedDirectionTodos(ctx, id, shortID(id), prevEnded, at, true, ops)
	}
}

// TaskKeepsConversation reports whether task t should stay grouped under live side conversation origin:
// if origin still actively supervises t (e.g. after a non-destructive unpin) it stays; otherwise an ended
// direction record hands older tasks back to main while allowing newer tasks from that chat to stay.
func TaskKeepsConversation(
	origin, taskOrigin, effectiveDir, main, owner string,
	leads []string,
	createdAt time.Time,
	directionEnded func(id string) (hasRecord bool, endedAt *time.Time),
) bool {
	if owner == origin && origin != "" && origin != main {
		return true
	}
	for _, id := range [...]string{origin, taskOrigin, effectiveDir} {
		if id == "" || id == main || slicesContains(leads, id) {
			continue
		}
		if has, endedAt := directionEnded(id); has && (endedAt == nil || !createdAt.After(*endedAt)) {
			return false
		}
	}
	return true
}

// OfferList builds the sorted active offer view slice for OfferRoutes.
func OfferList[T any, V any](offers map[string]T, current func(T) bool, makeView func(string, T) V, compare func(V, V) int) []V {
	list := make([]V, 0, len(offers))
	for id, o := range offers {
		if current(o) {
			list = append(list, makeView(id, o))
		}
	}
	slicesSortFunc(list, compare)
	return list
}

func slicesSortFunc[S ~[]E, E any](x S, cmp func(a, b E) int) {
	for i := 1; i < len(x); i++ {
		for j := i; j > 0 && cmp(x[j], x[j-1]) < 0; j-- {
			x[j], x[j-1] = x[j-1], x[j]
		}
	}
}

// FinishPinPromotion claims promoted to-dos and triggers tree and direction refreshes after pinning promotes a leader.
func FinishPinPromotion(ctx context.Context, id, shortID string, prev time.Time, ops DirectionTodoOps, treeSoon, dirsSoon func()) {
	ClaimPromotedDirectionTodos(ctx, id, shortID, prev, time.Time{}, false, ops)
	treeSoon()
	dirsSoon()
}

// PromoteDirectionRecord updates or initializes a direction record when promoted to a resident leader,
// returning the prior EndedAt fence if it was previously ended.
func PromoteDirectionRecord(
	outside bool,
	machine *string,
	endedAt, lastEndedAt **time.Time,
	at *time.Time,
	by *string,
	conversationOnly *bool,
	newMachine, userBy string,
	now time.Time,
) time.Time {
	if !outside && *machine == "" && newMachine != "" {
		*machine = newMachine
	}
	prev := ReopenDirectionFence(endedAt, lastEndedAt, at, now, true)
	*by, *conversationOnly = userBy, false
	return prev
}

// ReopenDirectionFence updates a direction's prior-end fence and clears EndedAt when an ended direction becomes active
// again, returning the recorded prior end timestamp (or zero if it was not ended). When resetAt is true, *at is moved
// to now to match makeDirection's active-since timestamp.
func ReopenDirectionFence(endedAt, lastEndedAt **time.Time, at *time.Time, now time.Time, resetAt bool) time.Time {
	if *endedAt == nil {
		return time.Time{}
	}
	prev := **endedAt
	*lastEndedAt = &prev
	*endedAt = nil
	if resetAt && at != nil {
		*at = now
	}
	return prev
}

// DerefTime returns *t or the zero time when t is nil.
func DerefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// PreserveDirectionTitle copies a direction's current display name back to assistant.titles when it leaves
// assistant.leaders so the conversation keeps the name the owner saw.
func PreserveDirectionTitle(
	id, curTitle, shown, dirMachine, cfgMachine, dirName, dirNameBy, userBy, assistantBy string,
	convMachine func(string, string) string,
	titleSet func(machine, id, title, by string),
) {
	shown = strings.TrimSpace(shown)
	if shown == "" || shown == curTitle {
		return
	}
	machine := cmp.Or(dirMachine, convMachine(id, cfgMachine), cfgMachine)
	by := assistantBy
	if dirName != "" && dirNameBy == userBy {
		by = userBy
	}
	titleSet(machine, id, shown, by)
}

// PriorEndedAt captures EndedAt timestamps for leaders newly added in next relative to before.
func PriorEndedAt(before, next []string, endedAt func(string) (time.Time, bool)) map[string]time.Time {
	var out map[string]time.Time
	for _, id := range next {
		if slicesContains(before, id) {
			continue
		}
		if at, ok := endedAt(id); ok {
			if out == nil {
				out = map[string]time.Time{}
			}
			out[id] = at
		}
	}
	return out
}

// SuperviseClaimedDirectionTasks attaches direction supervision to claimed open unsupervised Agent tasks and
// triggers turn-end recovery for each newly supervised task. Plain checklist to-dos without active linked Agents
// and active reporting-conversation tasks are left untouched. When supervise reports attached=false (for example
// because a concurrent explicit transfer already attached a ledger), watch is skipped.
func SuperviseClaimedDirectionTasks(
	ctx context.Context,
	dirID string,
	claimed []string,
	runtimeUnsupported bool,
	inspect func(id string) (hasSupervision, closed, cancelled, hasActiveAgent, reporting, ok bool),
	supervise func(context.Context, string, string) (bool, error),
	watch func(context.Context, string),
) {
	if dirID == "" || runtimeUnsupported || len(claimed) == 0 {
		return
	}
	for _, tid := range claimed {
		hasSup, closed, cancelled, hasActive, reporting, ok := inspect(tid)
		if !ok || hasSup || closed || cancelled || !hasActive || reporting {
			continue
		}
		if attached, err := supervise(ctx, tid, dirID); err != nil || !attached {
			continue
		}
		watch(ctx, tid)
	}
}

// PromoteAddedLeaders records each leader newly added in next relative to before and claims its open unassigned to-dos.
func PromoteAddedLeaders(
	ctx context.Context,
	before, next []string,
	priorEnded map[string]time.Time,
	record func(context.Context, string) (time.Time, error),
	shortID func(string) string,
	ops DirectionTodoOps,
) {
	for _, id := range next {
		if slicesContains(before, id) {
			continue
		}
		prev := priorEnded[id]
		if record != nil {
			if p, err := record(ctx, id); err != nil {
				ops.logf("direction %s promoted: record direction: %v", shortID(id), err)
			} else if !p.IsZero() {
				prev = p
			}
		}
		ClaimPromotedDirectionTodos(ctx, id, shortID(id), prev, time.Time{}, false, ops)
	}
}

// ClaimAddedLeaders runs ClaimPromotedDirectionTodos for every leader newly added in next relative to before.
func ClaimAddedLeaders(ctx context.Context, before, next []string, priorEnded map[string]time.Time, shortID func(string) string, ops DirectionTodoOps) {
	for _, id := range next {
		if slicesContains(before, id) {
			continue
		}
		ClaimPromotedDirectionTodos(ctx, id, shortID(id), priorEnded[id], time.Time{}, false, ops)
	}
}

func slicesContains(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
