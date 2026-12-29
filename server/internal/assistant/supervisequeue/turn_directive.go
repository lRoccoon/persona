package supervisequeue

import (
	"encoding/json"
	"slices"
	"time"
)

// TurnAgent is one agent of a task as a turn-scoped signal, a directive or a start names it: its computer and its
// session. The zero TurnAgent is the whole task: a verdict, or anything of a task that has one agent only, where a
// signal can only be that agent's. Nobody (ScopedTurnAgent) is a signal of a task with several agents that carries no
// session and that the turn ledger cannot place: no agent's directive covers it and no agent's mark is made of it.
type TurnAgent struct {
	machine, session string
	nobody           bool
}

// NewTurnAgent is the agent session on machine; without a session it is the whole task.
func NewTurnAgent(machine, session string) TurnAgent {
	if session == "" {
		return TurnAgent{}
	}
	return TurnAgent{machine: machine, session: session}
}

// ScopedTurnAgent is whom a directive to, a start of, or a signal of session on machine is about, in a task that has
// agents agents: that agent, or the whole task when it is the task's only one, so that such a task is read as it was
// before cutoffs were kept by agent. With several agents and no session it is nobody.
func ScopedTurnAgent(agents int, machine, session string) TurnAgent {
	if agents <= 1 {
		return TurnAgent{}
	}
	if session == "" {
		return TurnAgent{nobody: true}
	}
	return TurnAgent{machine: machine, session: session}
}

// Known reports whether a names an agent.
func (a TurnAgent) Known() bool { return a.session != "" }

// TurnDirectives is, for one task, when its supervisor last sent each of its agents a directive. The turn ledger keeps
// it beside the task-wide cutoff, which a verdict sets and which is all that was kept before (#48903): a message to one
// agent deals with what that agent said before it, and with nothing another agent said. The zero value has none. It is
// never changed in place (Noted), so a copy taken under the ledger's lock stays what it was.
type TurnDirectives struct{ sent []turnDirective }

type turnDirective struct {
	agent TurnAgent
	at    time.Time
}

// turnDirectiveStored is one agent's directive as the turn ledger's stored document spells it.
type turnDirectiveStored struct {
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

// MarshalJSON writes the directives as the ledger stores them: a list, in the order they were first noted.
func (d TurnDirectives) MarshalJSON() ([]byte, error) {
	stored := make([]turnDirectiveStored, 0, len(d.sent))
	for _, e := range d.sent {
		stored = append(stored, turnDirectiveStored{e.agent.machine, e.agent.session, e.at})
	}
	return json.Marshal(stored)
}

// UnmarshalJSON reads directives the ledger stored. An entry without a session names nobody and is left out.
func (d *TurnDirectives) UnmarshalJSON(data []byte) error {
	var stored []turnDirectiveStored
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	*d = TurnDirectives{}
	for _, e := range stored {
		if agent := NewTurnAgent(e.Machine, e.Session); agent.Known() && !e.At.IsZero() {
			*d, _ = d.Noted(agent, e.At)
		}
	}
	return nil
}

// At is when agent was last sent a directive; the zero time: never, or agent names nobody.
func (d TurnDirectives) At(agent TurnAgent) time.Time {
	for _, e := range d.sent {
		if agent.Known() && e.agent == agent {
			return e.at
		}
	}
	return time.Time{}
}

// Noted is d with a directive sent to agent at at. changed false: agent names nobody, or at is not later than what d
// has for it, and d is returned as it is.
func (d TurnDirectives) Noted(agent TurnAgent, at time.Time) (next TurnDirectives, changed bool) {
	if !agent.Known() || at.IsZero() || !at.After(d.At(agent)) {
		return d, false
	}
	sent := slices.Clone(d.sent)
	if i := slices.IndexFunc(sent, func(e turnDirective) bool { return e.agent == agent }); i >= 0 {
		sent[i].at = at.UTC()
	} else {
		sent = append(sent, turnDirective{agent: agent, at: at.UTC()})
	}
	return TurnDirectives{sent: sent}, true
}

// NoteTurnDirective records that task todo's supervisor gave a directive at at: to agent, in byAgent, or to the whole
// task when agent names nobody (a verdict, the task's only agent), in whole. Only a later time replaces what is kept.
// changed false: nothing was written.
func NoteTurnDirective(whole *map[string]time.Time, byAgent *map[string]TurnDirectives, todo string, agent TurnAgent, at time.Time) (changed bool) {
	if todo == "" || at.IsZero() || agent.nobody {
		return false
	}
	if agent.Known() {
		next, changed := (*byAgent)[todo].Noted(agent, at)
		if changed {
			if *byAgent == nil {
				*byAgent = map[string]TurnDirectives{}
			}
			(*byAgent)[todo] = next
		}
		return changed
	}
	if !at.After((*whole)[todo]) {
		return false
	}
	if *whole == nil {
		*whole = map[string]time.Time{}
	}
	(*whole)[todo] = at.UTC()
	return true
}

// TurnDirectiveCutoff is the time up to which a task's supervisor dealt with what agent said: the later of the whole
// task's cutoff (whole) and the last directive sent to agent itself (byAgent). For an agent nobody could tell it is
// the whole task's alone: a directive to one agent never covers a signal that may be another's.
func TurnDirectiveCutoff(whole time.Time, byAgent TurnDirectives, agent TurnAgent) time.Time {
	return laterOf(byAgent.At(agent), whole)
}

// TurnRetraction is one retraction of a task's turn-scoped signals that still wait: by a directive or a verdict of the
// task's supervisor, which retires what was said up to its cutoff, or by an agent's start, which retires that agent's
// reports of the turn before and the task's stop unless it is another agent's. It is about one agent's signals, or about the whole task's when its
// agent names nobody. The zero value is a start of the whole task.
type TurnRetraction struct {
	directive bool
	cutoff    time.Time
	agent     TurnAgent
}

// DirectiveRetraction is the retraction a directive to agent, or a verdict on the whole task (agent names nobody),
// makes of what was said up to cutoff.
func DirectiveRetraction(agent TurnAgent, cutoff time.Time) TurnRetraction {
	return TurnRetraction{directive: true, cutoff: cutoff, agent: agent}
}

// StartRetraction is the retraction a start of agent makes; a start nobody could name is one of any of the task's
// agents, as every start was before retractions were by agent.
func StartRetraction(agent TurnAgent) TurnRetraction {
	if !agent.Known() {
		agent = TurnAgent{}
	}
	return TurnRetraction{agent: agent}
}

// Directive reports whether r is a directive's or a verdict's, and not a start's.
func (r TurnRetraction) Directive() bool { return r.directive }

// covers reports whether r is about a signal of agent: any signal when r is the whole task's, else only one that is
// known to be its own agent's. A signal nobody could place stays: better told once more than another agent's lost.
func (r TurnRetraction) covers(agent TurnAgent) bool {
	return r.agent == TurnAgent{} || agent.Known() && agent == r.agent
}

// Retires reports whether r retires g, a signal of its task that still waits. stop: g is a stop of the task (any but a
// decision handed back), followUp: one a supervisor's follow-up raised. kept is asked only of a report at a start: the
// report was made after its agent's latest directive, in a turn of that agent that has not ended since.
//
// A start retires the starting agent's reports and the task's stop (the task works again), but not a stop known to be
// of another agent's turn: that agent still rests, and what it asked before it stopped is no late sibling of a stop
// somebody else's start took back. A directive retires what its agent said up to the cutoff, and no follow-up stop:
// that one asks for the directive.
func (r TurnRetraction) Retires(g TurnScoped, stop, followUp bool, kept func() bool) bool {
	switch {
	case stop && !r.directive:
		return !g.agent.Known() || r.covers(g.agent)
	case stop:
		return !followUp && r.covers(g.agent) && (r.cutoff.IsZero() || !g.turnAt.IsZero() && !g.turnAt.After(r.cutoff))
	case !g.report || !r.covers(g.agent):
		return false
	case r.directive:
		return !r.cutoff.IsZero() && (g.turnAt.IsZero() || !g.turnAt.After(r.cutoff))
	}
	return !kept()
}

// TurnEnded reports whether what the ledger keeps as a task's turn (of turnAgent, begun: it is past its start, last
// changed at at) shows that a turn of agent ended at or after since. Another agent's turn says nothing of agent's;
// for an agent nobody could tell, any turn of the task counts, as it did before cutoffs were kept by agent.
func TurnEnded(turnAgent TurnAgent, begun bool, at time.Time, agent TurnAgent, since time.Time) bool {
	return !since.IsZero() && begun && !at.Before(since) && (!agent.Known() || turnAgent == agent)
}

// Under is g read under the cutoffs the ledger keeps for its task (whole: the task's, byAgent: its agents'): the one
// of g's agent (TurnDirectiveCutoff). Of comes first.
func (g TurnScoped) Under(whole time.Time, byAgent TurnDirectives) TurnScoped {
	g.cutoff = TurnDirectiveCutoff(whole, byAgent, g.agent)
	return g
}

// dealt reports whether a directive dealt with g: one to g's agent, or to the whole task, no earlier than the turn g
// speaks of (Under).
func (g TurnScoped) dealt() bool {
	return !g.cutoff.IsZero() && !g.turnAt.IsZero() && !g.turnAt.After(g.cutoff)
}

// Suppressed reports whether g, a turn-scoped report or stop that arrives or is about to be told, was dealt with
// already: by a directive (Under), or by its sibling of the same turn having been handled (mark).
func (g TurnScoped) Suppressed(mark TurnHandledMark) bool { return g.dealt() || mark.Suppresses(g) }

// StruckRest is what a queued message tells besides what a retraction strikes from it; struck is asked of each of its
// signals, once. The message leaves its queue for what was struck, so the rest is gathered again and told in a message
// of its own: nobody got this one, and what it left in the deduplication history says nothing of the rest
// (ForgetWithdrawnStops). nil when nothing was struck: the message stays.
func StruckRest[G any](signals []G, struck func(G) bool) (rest []G) {
	hit := false
	for _, g := range signals {
		if struck(g) {
			hit = true
		} else {
			rest = append(rest, g)
		}
	}
	if !hit {
		return nil
	}
	return rest
}
