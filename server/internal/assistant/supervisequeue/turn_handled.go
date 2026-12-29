package supervisequeue

import (
	"encoding/json"
	"maps"
	"strings"
	"time"
)

// TurnHandledMark is what the turn ledger keeps, by task, of the turn-scoped report and stop that were delivered or
// retracted last, so that a late sibling signal for the same turn cannot wake the supervisor again.
// The zero mark keeps nothing. It is stored as the ledger always stored it (turnHandledStored), with the agent whose
// turn it is about when a handled signal named one: a mark from before it was kept (#48903) names nobody, and is any
// agent's sibling as it was.
type TurnHandledMark struct {
	reportKey string
	reportAt  time.Time
	idleKey   string
	idleAt    time.Time
	handledAt time.Time
	agent     TurnAgent
}

// turnHandledStored is a TurnHandledMark as the turn ledger's stored document spells it.
type turnHandledStored struct {
	ReportKey string    `json:"report_key,omitempty"`
	ReportAt  time.Time `json:"report_at,omitzero"`
	IdleKey   string    `json:"idle_key,omitempty"`
	IdleAt    time.Time `json:"idle_at,omitzero"`
	HandledAt time.Time `json:"handled_at,omitzero"`
	Machine   string    `json:"machine,omitempty"`
	Session   string    `json:"session,omitempty"`
}

// MarshalJSON writes the mark as the ledger stores it.
func (m TurnHandledMark) MarshalJSON() ([]byte, error) {
	return json.Marshal(turnHandledStored{m.reportKey, m.reportAt, m.idleKey, m.idleAt, m.handledAt, m.agent.machine, m.agent.session})
}

// UnmarshalJSON reads a mark the ledger stored.
func (m *TurnHandledMark) UnmarshalJSON(data []byte) error {
	var w turnHandledStored
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*m = TurnHandledMark{w.ReportKey, w.ReportAt, w.IdleKey, w.IdleAt, w.HandledAt, NewTurnAgent(w.Machine, w.Session)}
	return nil
}

// TurnScoped is a supervision signal as the handled marks read it: its task and key, whether it is a turn-scoped
// report or a turn-scoped stop (neither: the marks leave it alone), the time of the turn it speaks of (turnAt,
// SignalTurnTime), its own time, and the agent it is of (Of; nobody until then).
type TurnScoped struct {
	todo, key    string
	report, idle bool
	turnAt, at   time.Time
	agent        TurnAgent
	cutoff       time.Time // the directive cutoff of agent, as the ledger keeps it (Under); zero: none, or not read
}

// NewTurnScoped is the signal of task todo with key, a turn-scoped report or a turn-scoped stop (idle) or neither,
// that speaks of the turn at turnAt and is itself of at.
func NewTurnScoped(todo, key string, report, idle bool, turnAt, at time.Time) TurnScoped {
	return TurnScoped{todo: todo, key: key, report: report, idle: idle, turnAt: turnAt, at: at}
}

// Of is g as a signal of agent: the one it names, or the one whose turn the ledger keeps it under.
func (g TurnScoped) Of(agent TurnAgent) TurnScoped {
	g.agent = agent
	return g
}

// Scoped reports whether g is a turn-scoped report or stop of a task: only those do the handled marks read.
func (g TurnScoped) Scoped() bool { return g.todo != "" && (g.report || g.idle) }

// laterOf is the later of a and b: b when neither is.
func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// TurnScopedReportKey reports whether key is the key of a report about a turn, and not one of the reports that stand
// for something else (a missing delivery PR, a promise, a wait).
func TurnScopedReportKey(key string) bool {
	for _, prefix := range []string{"missing-delivery-pr:", "promise:", "wait-until-dialog@", "agent-wait-linked@", "closeout-wait@"} {
		if strings.HasPrefix(key, prefix) {
			return false
		}
	}
	return true
}

// SignalTurnTime is the time of the turn a signal speaks of: for a report, the later of its latest report and the
// time its key names; for a stop, the time a supervisor follow-up key names; otherwise, and when neither says, at.
func SignalTurnTime(report, idle bool, key string, latestReportAt, at time.Time) time.Time {
	stamp := func(prefix string) time.Time {
		t, err := time.Parse(time.RFC3339Nano, strings.TrimPrefix(key, prefix))
		if err != nil {
			return time.Time{}
		}
		return t
	}
	if report {
		if keyAt := stamp(ReadonlyStopKey); !latestReportAt.IsZero() || !keyAt.IsZero() {
			return laterOf(latestReportAt, keyAt)
		}
	} else if idle {
		if keyAt := stamp("supervisor-follow-up:"); !keyAt.IsZero() {
			return keyAt
		}
	}
	return at
}

// RecordTurnHandled records the delivered or retracted turn-scoped reports and stops of list (scoped reads each) in
// handled, so a late sibling signal for the same turn cannot re-wake the supervisor. It returns what it replaced, for
// RestoreTurnHandled: the marks before, by task, and whether each task had one; changed false: nothing was written.
func RecordTurnHandled[G any](handled *map[string]TurnHandledMark, list []G, scoped func(G) TurnScoped, now time.Time) (map[string]TurnHandledMark, map[string]bool, bool) {
	type batchKinds struct{ report, idle bool }
	inBatch := map[string]batchKinds{}
	signals := make([]TurnScoped, 0, len(list))
	for _, raw := range list {
		g := scoped(raw)
		if !g.Scoped() || g.agent.nobody {
			continue // nobody's signal is no agent's sibling: no mark is made of it, so none can suppress another's
		}
		k := inBatch[g.todo]
		if g.report {
			k.report = true
		} else {
			k.idle = true
		}
		inBatch[g.todo] = k
		signals = append(signals, g)
	}
	if len(inBatch) == 0 {
		return nil, nil, false
	}
	prev := map[string]TurnHandledMark{}
	had := map[string]bool{}
	changed := false
	for _, g := range signals {
		if *handled == nil {
			*handled = map[string]TurnHandledMark{}
		}
		cur, ok := (*handled)[g.todo]
		if _, saved := prev[g.todo]; !saved {
			prev[g.todo] = cur
			had[g.todo] = ok
		}
		next := cur
		if g.agent.Known() {
			if next.agent.Known() && next.agent != g.agent {
				next = TurnHandledMark{} // another agent's turn: what was handled of the one before is no sibling of this one's
			}
			next.agent = g.agent
		}
		// What a directive dealt with was handled when the directive was given, not when its bookkeeping got here: a
		// report the agent's next turn made in between is no late sibling of it.
		at := now
		if g.dealt() {
			at = g.cutoff
		}
		if g.report {
			repAt := g.turnAt
			if repAt.IsZero() {
				repAt = now
			}
			if !inBatch[g.todo].idle && next.idleKey != "" && repAt.After(next.handledAt) {
				next.idleKey, next.idleAt = "", time.Time{}
			}
			next.reportKey = g.key
			next.reportAt = laterOf(next.reportAt, repAt)
			next.handledAt = laterOf(next.handledAt, at)
		} else {
			if !inBatch[g.todo].report && next.reportKey != "" && g.turnAt.After(next.reportAt) {
				next.reportKey, next.reportAt = "", time.Time{}
			}
			next.idleKey = g.key
			next.idleAt = laterOf(next.idleAt, g.turnAt)
			if !g.dealt() {
				at = laterOf(g.at, now)
			}
			next.handledAt = laterOf(next.handledAt, at)
		}
		if next != cur {
			(*handled)[g.todo] = next
			changed = true
		}
	}
	return prev, had, changed
}

// RestoreTurnHandled puts back in handled what RecordTurnHandled replaced (prev, had): its write did not land.
func RestoreTurnHandled(handled map[string]TurnHandledMark, prev map[string]TurnHandledMark, had map[string]bool) {
	for id := range prev {
		if had[id] {
			handled[id] = prev[id]
		} else {
			delete(handled, id)
		}
	}
}

// ForgetTurnHandled takes out of handled the report or stop each signal of list was recorded with, by its key, and a
// task's mark once it keeps neither: a queued copy that was removed before delivery handled nothing.
func ForgetTurnHandled[G any](handled map[string]TurnHandledMark, list []G, scoped func(G) TurnScoped) (changed bool) {
	for _, raw := range list {
		g := scoped(raw)
		mark, ok := handled[g.todo]
		if g.todo == "" || !ok {
			continue
		}
		updated := false
		if g.report && mark.reportKey == g.key {
			mark.reportKey, mark.reportAt, updated = "", time.Time{}, true
		} else if g.idle && mark.idleKey == g.key {
			mark.idleKey, mark.idleAt, updated = "", time.Time{}, true
		}
		if updated {
			if mark.reportKey == "" && mark.idleKey == "" {
				delete(handled, g.todo)
			} else {
				handled[g.todo] = mark
			}
			changed = true
		}
	}
	return changed
}

// Suppresses reports whether the mark makes g a late sibling of what was handled already: a stop of a turn whose
// report was handled no earlier, or a report of a turn whose stop was. A signal with no turn time is never one, and
// neither is nobody's signal, nor any signal when the mark is about the turn of an agent that is not its own. A mark
// that names no agent (one kept before marks named any, or of a task with one agent) is read as before.
func (m TurnHandledMark) Suppresses(g TurnScoped) bool {
	if g.turnAt.IsZero() || g.agent.nobody || m.agent.Known() && g.agent != m.agent {
		return false
	}
	if g.idle {
		return m.reportKey != "" && m.idleKey != g.key && !g.turnAt.After(m.reportAt)
	}
	return g.report && m.idleKey != "" && m.reportKey != g.key && !g.turnAt.After(m.handledAt)
}

// SiblingSaid reports whether g, a turn-scoped report or stop of kind, is the late sibling of what the deduplication
// history last accepted for its task's turn (prevKind at prevAt; "": nothing): the other kind, for a turn no later.
func (g TurnScoped) SiblingSaid(kind, prevKind string, prevAt time.Time) bool {
	return g.Scoped() && prevKind != "" && prevKind != kind && !g.turnAt.IsZero() && !g.turnAt.After(prevAt)
}

// BatchMark is the kind and the time the deduplication history keeps of a task's turn once g, of kind, is accepted
// at now: g's turn time (a stop's own time when that is later; now when it has none), and, when the same batch
// accepted a signal of the turn before (inBatch: prevKind at prevAt), "both" for the other kind and the later time.
func (g TurnScoped) BatchMark(kind string, now time.Time, prevKind string, prevAt time.Time, inBatch bool) (string, time.Time) {
	at := g.turnAt
	if g.idle && g.at.After(at) {
		at = g.at
	}
	if at.IsZero() {
		at = now.UTC()
	}
	if inBatch {
		if prevKind != "" && prevKind != kind {
			kind = "both"
		}
		at = laterOf(prevAt, at)
	}
	return kind, at.UTC()
}

// ToldMark is the next told mark of a turn's signal on the ledger: told at told (nil: not yet), taken back before
// anybody got it or not (wasTakenBack). takenBack: it is being marked as taken back, not as told; accepted: though it
// is told already, because its queued copy left its queue before any send of it began. A signal that is told from now
// on is told now, also one that was taken back before; one that nobody was told yet is taken back; one that is told
// stays told unless accepted. ok false: the mark stays as it is.
func ToldMark(told *time.Time, wasTakenBack, takenBack, accepted bool, now time.Time) (next *time.Time, ok bool) {
	if told != nil && (wasTakenBack == takenBack || takenBack && !accepted) {
		return told, false
	}
	if told == nil || !takenBack {
		return &now, true
	}
	return told, true
}

// RetractedStop says what a retraction makes of a signal it retires. A directive or a verdict dealt with what it
// retires: told. A start only takes back what still waits (waits), and leaves what the ledger has as taken back
// before (ledgerTakenBack: it matches the ledger's signal, which is taken back) as nobody having got it: neither.
func RetractedStop(fromDirective, waits, ledgerTakenBack bool) (told, back bool) {
	if !fromDirective && waits {
		return false, true
	}
	return fromDirective || !ledgerTakenBack, false
}

// WithdrawnStop is the parts of an agent's stop that name its slot in the deduplication history: the signal's own
// parts of the fingerprint's key, and the stretch it reserved (key).
type WithdrawnStop struct {
	todo, machine, session, kind, report, to, key string
}

// NewWithdrawnStop is the stop of kind that session on machine made for task todo, with its report words, the
// supervisor it was for (to) and the stretch it reserved (key).
func NewWithdrawnStop(todo, machine, session, kind, report, to, key string) WithdrawnStop {
	return WithdrawnStop{todo: todo, machine: machine, session: session, kind: kind, report: report, to: to, key: key}
}

// ForgetWithdrawnStops is history without the slots of stops: the words last accepted for those agents' stops of
// their tasks reached nobody, so the same words are told when the turn's judgment is put back (#42491). A slot is
// found by the signal's own parts of the fingerprint's key (a JSON list of seven or eight parts), without rendering
// an entry; stretch is the stretch a fingerprint reserved ("" before #5732: any). history itself is left as it is.
func ForgetWithdrawnStops[F any](history map[string]F, stops []WithdrawnStop, stretch func(F) string) map[string]F {
	next := maps.Clone(history)
	for _, g := range stops {
		maps.DeleteFunc(next, func(key string, seen F) bool {
			var parts []string
			if json.Unmarshal([]byte(key), &parts) != nil || len(parts) < 7 || len(parts) > 8 || stretch(seen) != "" && stretch(seen) != g.key {
				return false
			}
			to := ""
			if len(parts) == 8 {
				to = parts[7]
			}
			return parts[0] == g.todo && parts[1] == g.machine && parts[3] == g.session && parts[5] == g.kind && parts[6] == g.report && to == g.to
		})
	}
	return next
}
