package fleetstate

import (
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CloneInteraction returns a value copy of ix whose mutable slice and pointer
// fields are defensively cloned so pure query, mirror, and presentation callers
// cannot mutate live active-card state held by cardbook.
func CloneInteraction(ix proto.Interaction) proto.Interaction {
	if ix.ToolInput != nil {
		ix.ToolInput = slices.Clone(ix.ToolInput)
	}
	if ix.AlwaysKeys != nil {
		ix.AlwaysKeys = slices.Clone(ix.AlwaysKeys)
	}
	if ix.AlwaysHonored != nil {
		v := *ix.AlwaysHonored
		ix.AlwaysHonored = &v
	}
	if ix.SeenAt != nil {
		t := *ix.SeenAt
		ix.SeenAt = &t
	}
	if ix.NativeQuestionIndices != nil {
		ix.NativeQuestionIndices = slices.Clone(ix.NativeQuestionIndices)
	}
	return ix
}

// ActiveCardView is a read-only point-in-time snapshot of one active fleet card.
// Query, mirror, journal-retention and presentation paths read immutable copies
// through this projection; the live card stays in cardbook. Fields stay unexported so the package adds no exported-field
// record.
type ActiveCardView struct {
	ix               proto.Interaction
	display          proto.Interaction
	receivedAt       time.Time
	claimed          bool
	told             bool
	local            bool
	codex            bool
	hasPrepared      bool
	preparedWaiting  bool
	preparedTerminal bool
	preparedDurable  bool
	preparedGen      uint64
	graceEnded       bool
	expired          bool
	routed           bool
	routeWaking      bool
	routeTodo        string
	routeWork        string
}

// NewActiveCardView builds an immutable read-only projection from one active card.
// Both ix and display are defensively cloned at capture time.
func NewActiveCardView(
	ix, display proto.Interaction,
	receivedAt time.Time,
	claimed, told, local, codex bool,
	hasPrepared, preparedWaiting, preparedTerminal, preparedDurable bool,
	preparedGen uint64,
) ActiveCardView {
	return ActiveCardView{
		ix:               CloneInteraction(ix),
		display:          CloneInteraction(display),
		receivedAt:       receivedAt,
		claimed:          claimed,
		told:             told,
		local:            local,
		codex:            codex,
		hasPrepared:      hasPrepared,
		preparedWaiting:  preparedWaiting,
		preparedTerminal: preparedTerminal,
		preparedDurable:  preparedDurable,
		preparedGen:      preparedGen,
	}
}

func (v ActiveCardView) Ix() proto.Interaction      { return CloneInteraction(v.ix) }
func (v ActiveCardView) Display() proto.Interaction { return CloneInteraction(v.display) }
func (v ActiveCardView) ReceivedAt() time.Time      { return v.receivedAt }
func (v ActiveCardView) Claimed() bool              { return v.claimed }
func (v ActiveCardView) Told() bool                 { return v.told }
func (v ActiveCardView) Local() bool                { return v.local }
func (v ActiveCardView) Codex() bool                { return v.codex }
func (v ActiveCardView) HasPrepared() bool          { return v.hasPrepared }
func (v ActiveCardView) PreparedWaiting() bool      { return v.preparedWaiting }
func (v ActiveCardView) PreparedTerminal() bool     { return v.preparedTerminal }
func (v ActiveCardView) PreparedDurable() bool      { return v.preparedDurable }
func (v ActiveCardView) PreparedGen() uint64        { return v.preparedGen }

// WithEnding adds how far the card's end has come: its grace period ran out, or its deadline did.
func (v ActiveCardView) WithEnding(graceEnded, expired bool) ActiveCardView {
	v.graceEnded, v.expired = graceEnded, expired
	return v
}

// WithRoute adds that supervisors hold the card on its way up to the user: the to-do and the work it goes up for, and
// whether a wake carrying it is in flight.
func (v ActiveCardView) WithRoute(todo, work string, waking bool) ActiveCardView {
	v.routed, v.routeTodo, v.routeWork, v.routeWaking = true, todo, work, waking
	return v
}

func (v ActiveCardView) ID() string        { return v.ix.ID }
func (v ActiveCardView) MachineID() string { return v.ix.MachineID }
func (v ActiveCardView) SessionID() string { return v.ix.SessionID }
func (v ActiveCardView) GraceEnded() bool  { return v.graceEnded }
func (v ActiveCardView) Expired() bool     { return v.expired }
func (v ActiveCardView) Routed() bool      { return v.routed }
func (v ActiveCardView) RouteTodo() string { return v.routeTodo }
func (v ActiveCardView) RouteWork() string { return v.routeWork }
func (v ActiveCardView) RouteWaking() bool { return v.routeWaking }
func (v ActiveCardView) StillPending() bool {
	return !v.claimed && (!v.hasPrepared || !v.preparedTerminal)
}

// BuildPendingCardsSnapshot projects one atomic slice of active card views plus
// authoritative review cards into the sorted display list, told set, and
// receive-time map used by transport and visibility projections.
func BuildPendingCardsSnapshot(
	views []ActiveCardView,
	reviewCards []proto.Interaction,
	reviewTool string,
	decorate func(proto.Interaction) proto.Interaction,
) ([]proto.Interaction, map[string]bool, map[string]time.Time) {
	out := make([]proto.Interaction, 0, len(views)+len(reviewCards))
	told := make(map[string]bool, len(views))
	receivedAt := make(map[string]time.Time, len(views))
	for _, v := range views {
		ix := v.Display()
		out = append(out, ix)
		if v.Told() {
			told[ix.ID] = true
		}
		receivedAt[ix.ID] = v.ReceivedAt()
	}
	reviewCurrent := make(map[string]bool, len(reviewCards))
	for _, ix := range reviewCards {
		reviewCurrent[ix.ID] = true
	}
	seen := make(map[string]bool, len(out)+len(reviewCards))
	unique := out[:0]
	for _, ix := range out {
		if ix.ToolName == reviewTool && !reviewCurrent[ix.ID] {
			continue
		}
		if !seen[ix.ID] {
			seen[ix.ID] = true
			unique = append(unique, ix)
		}
	}
	for _, ix := range reviewCards {
		if !seen[ix.ID] {
			seen[ix.ID] = true
			unique = append(unique, ix)
		}
	}
	out = unique
	if decorate != nil {
		for i := range out {
			out[i] = decorate(out[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return interactionLess(out[i], out[j]) })
	return out, told, receivedAt
}

// interactionLess gives card lists a total order: oldest first, and equal
// timestamps tie-broken by id. Active card views are read from a map, so without
// the id tie-break equal-time cards would keep a different order on each read.
func interactionLess(a, b proto.Interaction) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// UnclaimedDisplayCards extracts display projections of unclaimed cards; when
// sortByCreated is true the result is ordered by CreatedAt ascending.
func UnclaimedDisplayCards(views []ActiveCardView, sortByCreated bool) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(views))
	for _, v := range views {
		if !v.Claimed() {
			out = append(out, v.Display())
		}
	}
	if sortByCreated {
		sort.Slice(out, func(i, j int) bool { return interactionLess(out[i], out[j]) })
	}
	return out
}

// UnclaimedRawCards extracts cloned raw interactions of unclaimed cards.
func UnclaimedRawCards(views []ActiveCardView) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(views))
	for _, v := range views {
		if !v.Claimed() {
			out = append(out, v.Ix())
		}
	}
	return out
}

// DismissedReason maps a terminal unanswered history status to its dismiss reason.
func DismissedReason(status string) string {
	if status == "expired" {
		return proto.DismissedExpired
	}
	return proto.DismissedWithdrawn
}

// StoredOutcome maps a durable interaction outcome query into the resumable hook resolution.
func StoredOutcome(status string, res *proto.Resolution, err error) (string, proto.Resolution, bool) {
	switch {
	case err != nil || status == "" || status == "pending":
		return status, proto.Resolution{}, false
	case res != nil && (status == "resolved" || status == "cancelled" && res.Cancel):
		return status, *res, true
	default:
		r := proto.Resolution{Dismiss: true}
		if res != nil && res.Dismiss {
			r = *res
		}
		if r.Reason == "" && (status == "expired" || status == "cancelled") {
			r.Reason = DismissedReason(status)
		}
		return status, r, true
	}
}

// TerminalReconciled reports whether a hook card's tool call can be reconciled
// against the terminal transcript (an ExitPlanMode plan or a resumable Claude
// Code hook permission). Local, prepared, or already-claimed cards are excluded.
func TerminalReconciled(ix proto.Interaction, hasLocal, hasPrepared, claimed bool) bool {
	if hasLocal || hasPrepared || claimed {
		return false
	}
	switch ix.Kind {
	case proto.IxPlan:
		return ix.ToolName == "ExitPlanMode"
	case proto.IxPermission:
		return (ix.ToolUseID != "" || len(ix.ToolInput) > 0) && ix.Agent == "" && ix.Resumable
	}
	return false
}

// ExpectationMatches checks an occurrence/timestamp expectation against live ix
// under the active-card claim lock.
func ExpectationMatches(createdAt *time.Time, occurrence *proto.Interaction, live proto.Interaction, same func(proto.Interaction, proto.Interaction) bool) bool {
	if occurrence != nil {
		if !occurrence.Detachable && occurrence.CreatedAt.IsZero() {
			return true
		}
		return same(*occurrence, live)
	}
	return createdAt == nil || live.CreatedAt.Equal(*createdAt)
}
