package cardroute

import (
	"cmp"
	"time"
)

// Route is where a pending card is on its way to the user: the conversations it goes through, nearest first (the
// ladder), the rung it waits at (step), the computer that rung runs on (machines, parallel to ladder, with machine as
// the fallback), and the timing that identifies one appearance of the card.
//
// A Route is part of a card, under cardbook's lock. It declares no lock of its own: every operation assumes the caller
// holds that lock and never does IO.
type Route struct {
	todo     string
	machine  string   // where its initial rung is (fallback when machines is empty)
	machines []string // per-rung canonical computer, parallel to ladder
	ladder   []string
	step     int
	routedAt time.Time // when this route began
	since    time.Time
	held     time.Time // when it reached this rung: the busy hold counts from here
	// maybeTold: a question card restored after a restart. Whether the user was told of it is not kept, so should it
	// ring again its timeout only puts it back on the apps.
	maybeTold        bool
	delivered        bool      // this rung has actually received the card, rather than merely queued its signal
	deliveryFailedAt time.Time // current rung's relay could not be queued; equal to held, so a new rung clears it
	inTurn           time.Time // held when this rung was shown the card in its turn (ShownInTurn)
	wakeInFlight     bool      // true while an A2A assistant wake carrying this card in-turn is in flight
	// unattended: an unattended permission stays held through expiry unless its reviewer fails.
	unattended      bool
	standaloneUntil time.Time // when a permission with no open to-do becomes answerable in the app
	// A card that runs past its last rung goes back to its task's supervisor (reminded) and stays there (parked) until
	// the owner decides.
	reminded, parked bool
	reminders        int
	// onChain: the card climbs the custody chain of the agent that raised it; ladder is that chain.
	onChain bool
	work    string
	tasks   []string // onChain: per rung, the A2A task an agent rung is asked on ("" for a conversation)
}

// Ask is a new ordinary or supervised-to-do question route: the ladder the task's supervision resolves, its canonical
// computers and the task it belongs to. Every timing field starts at now.
func Ask(todo, home string, machines, ladder []string, now time.Time) *Route {
	return &Route{todo: todo, machine: home, machines: machines, ladder: ladder, routedAt: now, since: now, held: now}
}

// Internal is a card handed to one accountable internal reviewer (a non-six-class card, a standalone permission or a
// watch command). It waits at the single rung until until, after which it becomes answerable in the owner's app.
func Internal(todo, home, rung string, until, now time.Time) *Route {
	return &Route{todo: todo, machine: home, machines: []string{home}, ladder: []string{rung},
		routedAt: now, since: now, held: now, standaloneUntil: until}
}

// MarkUnattended marks the route as an unattended permission that stays held through expiry unless its reviewer fails.
func (r *Route) MarkUnattended() { r.unattended = true }

// Chain is a dispatched agent's card climbing its custody chain. work is the task the owner's answer is recorded as;
// tasks is the per-rung A2A task ("" for a conversation rung).
func Chain(home string, machines, ladder, tasks []string, work string, now time.Time) *Route {
	return &Route{machine: home, machines: machines, ladder: ladder, routedAt: now, since: now, held: now,
		onChain: true, work: work, tasks: tasks}
}

// Restored is a route rebuilt after a restart. A question may already have rung the user before the restart, so it is
// marked maybeTold; an approval is not quiet and rings again.
func Restored(todo, home string, machines, ladder []string, question bool, now time.Time) *Route {
	return &Route{todo: todo, machine: home, machines: machines, ladder: ladder, routedAt: now, since: now, held: now,
		maybeTold: question}
}

// At is the conversation the card waits at now ("" when the step is past the ladder).
func (r *Route) At() string {
	if r == nil || r.step >= len(r.ladder) {
		return ""
	}
	return r.ladder[r.step]
}

// MachineAt is the canonical computer the current rung runs on, falling back to the route's home machine.
func (r *Route) MachineAt() string {
	if r == nil {
		return ""
	}
	if r.step >= 0 && r.step < len(r.machines) && r.machines[r.step] != "" {
		return r.machines[r.step]
	}
	return r.machine
}

// Step is the current rung index.
func (r *Route) Step() int { return r.step }

// Len is the number of rungs.
func (r *Route) Len() int { return len(r.ladder) }

// contains reports whether self is any rung of the ladder.
func (r *Route) contains(self string) bool {
	if r == nil {
		return false
	}
	for _, rung := range r.ladder {
		if rung == self {
			return true
		}
	}
	return false
}

// containsFromStep reports whether self is the current rung or one above it.
func (r *Route) containsFromStep(self string) bool {
	if r == nil {
		return false
	}
	for i := r.step; i < len(r.ladder); i++ {
		if r.ladder[i] == self {
			return true
		}
	}
	return false
}

// Todo is the supervised task this route is bound to ("" for a standalone card).
func (r *Route) Todo() string { return r.todo }

// Work is the chain task the owner's answer is recorded as.
func (r *Route) Work() string { return r.work }

// Held is when the card reached the current rung; the busy hold and relay occurrence bind to it.
func (r *Route) Held() time.Time { return r.held }

// RoutedAt is when this route began; a non-supervisory relay occurrence binds to it.
func (r *Route) RoutedAt() time.Time { return r.routedAt }

// Since is when the current rung's hold clock last started.
func (r *Route) Since() time.Time { return r.since }

// InTurn is the time the current rung was shown the card in its turn.
func (r *Route) InTurn() time.Time { return r.inTurn }

// MaybeTold reports whether a restored question may already have rung the user.
func (r *Route) MaybeTold() bool { return r.maybeTold }

// ShownInTurn says the rung the card waits at was shown it in its turn.
func (r *Route) ShownInTurn() bool { return !r.inTurn.IsZero() && r.inTurn.Equal(r.held) }

// OnChain reports whether the route climbs a custody chain.
func (r *Route) OnChain() bool { return r.onChain }

// Parked reports whether the card is past its last rung and stays with its task's supervisor.
func (r *Route) Parked() bool { return r.parked }

// Reminded reports whether the supervisor has been reminded at least once.
func (r *Route) Reminded() bool { return r.reminded }

// Reminders is how many times the parked supervisor has been reminded.
func (r *Route) Reminders() int { return r.reminders }

// Delivered reports whether the current rung has actually received the card.
func (r *Route) Delivered() bool { return r.delivered }

// WakeInFlight reports whether an in-turn wake carrying the card is in flight.
func (r *Route) WakeInFlight() bool { return r.wakeInFlight }

// StandaloneUntil is when a no-to-do permission becomes answerable in the app.
func (r *Route) StandaloneUntil() time.Time { return r.standaloneUntil }

// DeliveryFailedAt is the time the current rung's relay failed to queue; equal to Held while the rung is unchanged.
func (r *Route) DeliveryFailedAt() time.Time { return r.deliveryFailedAt }

// TaskAtStep is the A2A task the current chain rung is asked on ("" for a conversation rung).
func (r *Route) TaskAtStep() (string, bool) {
	if r == nil || r.step < 0 || r.step >= len(r.tasks) {
		return "", false
	}
	return r.tasks[r.step], true
}

// RungAt is the conversation at ladder index i ("" when out of range).
func (r *Route) RungAt(i int) string {
	if r == nil || i < 0 || i >= len(r.ladder) {
		return ""
	}
	return r.ladder[i]
}

// IsRung reports whether the route currently waits at to.
func (r *Route) IsRung(to string) bool { return r != nil && r.At() == to }

// IsFor reports whether the route waits at to and belongs to todo.
func (r *Route) IsFor(to, todo string) bool {
	return r != nil && r.At() == to && r.todo == todo
}

// RelayBinding returns the held time and canonical computer of rung to while the route waits there, so a relay can be
// bound to that occurrence. The caller keeps card-level checks.
func (r *Route) RelayBinding(to string) (held time.Time, machine string, ok bool) {
	if r == nil || r.At() != to {
		return time.Time{}, "", false
	}
	return r.held, r.MachineAt(), true
}

// HeldBy reports whether the route is the unshown card of todo waiting at to.
func (r *Route) HeldBy(todo, to string) bool {
	return r != nil && r.todo == todo && r.At() == to && !r.ShownInTurn()
}

// WakeInFlightFor reports whether todo's card waits at to with an in-flight wake.
func (r *Route) WakeInFlightFor(todo, to string) bool {
	return r != nil && r.todo == todo && r.At() == to && r.wakeInFlight
}

// AnswersFrom reports whether conversation self may answer the route's card: a custody chain is answerable by the
// conversation that dispatched the agent, each rung's space lead and main (main answers every chain card); an ordinary
// ladder is answerable by self when it is the current rung or one above it. main is an external fact the caller reads.
// It returns the task or chain work the answer belongs to. The caller keeps card-level facts (claimed, the card's own
// session) and the step-past-ladder check.
func (r *Route) AnswersFrom(self string, main bool) (string, bool) {
	if r == nil || r.step >= len(r.ladder) {
		return "", false
	}
	if r.onChain {
		if main || r.contains(self) {
			return cmp.Or(r.todo, r.work), true
		}
		return "", false
	}
	if !main && !r.containsFromStep(self) {
		return "", false
	}
	return r.todo, true
}
