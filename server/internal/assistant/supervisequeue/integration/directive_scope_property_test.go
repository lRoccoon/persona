package integration_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant"
)

// What may happen to a task with two agents, one letter each. The first agent (stopAgent) asks questions, the second
// (scopeOther) reports that it is blocked, so that each has a slot of its own among what waits.
const (
	scopeOpReportA = 'a' // the first agent reports
	scopeOpReportB = 'b' // the second agent reports
	scopeOpWriteA  = 'A' // the supervisor sends the first agent a message
	scopeOpWriteB  = 'B' // the supervisor sends the second agent a message
	scopeOpStartA  = 's' // the first agent's turn starts
	scopeOpStartB  = 't' // the second agent's turn starts
	scopeOpVerdict = 'v' // the supervisor sends the task back for rework: a verdict on the whole task
	scopeOpPass    = 'p' // time passes: what gathers goes out
	scopeOpRestart = 'x' // the manager ends and another starts
	scopeOps       = "abABstvpx"
)

// scopeSaid is one thing the model expects the supervisor to hear of: a report, or the task's stop.
type scopeSaid struct {
	agent int       // 0: the first agent, 1: the second; the stop is the first's (the ledger's turn is its)
	words string    // what only this one says
	waits bool      // it waits for its message
	due   time.Time // when that message goes out
	got   int       // how many times the supervisor got it
	free  bool      // the model does not say whether it is told: at most once
	maybe bool      // free, and it may still wait
	after bool      // made after the supervisor wrote to its agent: a start of that agent may keep it
}

// scopeModel is what the supervisor must have got, worked out from what happened alone: it knows nothing of the
// manager's ledger, queue, handled marks or deduplication history.
type scopeModel struct {
	said     []*scopeSaid
	wrote    [2]bool // the supervisor wrote to the agent
	verdicts int     // how many times the task was sent back
}

// now brings the model to the present: once the time of anything that waits has come, a message went out, and it
// took everything that waited with it. Where only something that may wait has come to its time, the model no longer
// says of what else waited whether it went out with it.
func (m *scopeModel) now() {
	due := func(r *scopeSaid) bool { return !time.Now().Before(r.due) }
	sure := slices.ContainsFunc(m.said, func(r *scopeSaid) bool { return r.waits && due(r) })
	if !sure && !slices.ContainsFunc(m.said, func(r *scopeSaid) bool { return r.maybe && due(r) }) {
		return
	}
	for _, r := range m.said {
		switch {
		case r.waits && sure:
			r.waits = false
			r.got++
		case r.waits:
			r.waits, r.free, r.maybe = false, true, true
		case r.maybe && (sure || due(r)):
			r.maybe = false
		}
	}
}

// waiting is whether agent has a report that waits or may wait (the stop is not a report: words is its reason).
func (m *scopeModel) waiting(agent int) bool {
	for _, r := range m.said {
		if r.agent == agent && (r.waits || r.maybe) && r.words != stopReason {
			return true
		}
	}
	return false
}

// dealt is the supervisor dealing with what agent said and what still waits; all: with the whole task.
func (m *scopeModel) dealt(agent int, all bool) {
	m.now()
	for _, r := range m.said {
		if all || r.agent == agent {
			r.waits, r.maybe = false, false
		}
	}
}

// started is agent's turn starting: its reports of the turn before are retired, unless they were made after the
// supervisor wrote to it (those may be of the turn that starts). The task's stop: the model does not say, since
// whose stop it is once a turn started is the ledger's to know.
func (m *scopeModel) started(agent int) {
	m.now()
	for _, r := range m.said {
		switch {
		case r.words == stopReason, r.agent == agent && r.after:
			if r.waits {
				r.waits, r.free, r.maybe = false, true, true
			}
		case r.agent == agent:
			r.waits, r.maybe = false, false
		}
	}
}

// verdict is the supervisor sending the task back for rework.
func (w *scopeWorld) verdict(svc *assistant.Service) {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"todo_id": stopTask, "verdict": "rework", "note": "The tests are missing."})
	if res := svc.Tool(w.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: rewoundChat, Name: "task_review", Arguments: raw}); res.IsError {
		w.t.Fatal(toolResultText(res))
	}
	synctest.Wait()
}

// playScopes lets ops happen to a task with two agents (stopped: the first one's turn ended unfinished, and its stop
// waits) and compares, after each, what the supervisor got with what the model says. At the end everything settles,
// under one more manager.
func playScopes(t *testing.T, stopped bool, ops string) (err error) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		w, m := bareScopeWorld(t), &scopeModel{}
		if stopped {
			w = newScopeWorld(t)
			m.said = append(m.said, &scopeSaid{words: stopReason, waits: true, due: time.Now().Add(stopGather)})
		}
		agents := [2]string{stopAgent, scopeOther}
		var svc *assistant.Service
		shut := func() {
			if svc != nil {
				w.end()
				svc = nil
			}
		}
		defer shut()
		// running is a manager with room for cost more: no manager lives past its first upkeep (stopLife).
		running := func(cost time.Duration) *assistant.Service {
			if svc != nil && time.Since(w.born)+cost > stopLife {
				shut()
			}
			if svc == nil {
				svc = w.begin()
			}
			return svc
		}
		check := func(i int, op rune) error {
			m.now()
			for _, r := range m.said {
				if got := w.told(r.words); got > 1 || !r.free && got != r.got {
					return fmt.Errorf("after %q of %q (step %d, stopped %v): the supervisor got %q %d times, want %d (free %v): %q",
						op, ops, i, stopped, r.words, got, r.got, r.free, w.sentSince(0))
				}
			}
			return nil
		}
		play := func(op rune) {
			switch op {
			case scopeOpReportA, scopeOpReportB:
				agent := strings.IndexRune("ab", op)
				if m.now(); m.waiting(agent) {
					return // its earlier report still waits in the slot this one would take
				}
				shut()                       // a report is made here by adding it to what the store keeps, which no running manager may see change
				time.Sleep(time.Millisecond) // sleep-ok: no two things of this test's virtual clock are of one instant
				r := w.kept(agents[agent], [2]string{"question", "blocked"}[agent], time.Now())
				w.more(r.copy())
				m.said = append(m.said, &scopeSaid{agent: agent, words: r.words, waits: true, due: r.at.Add(stopGather), after: m.wrote[agent]})
			case scopeOpWriteA, scopeOpWriteB:
				agent := strings.IndexRune("AB", op)
				svc := running(stopStep)
				m.dealt(agent, false)
				m.wrote[agent] = true
				w.writes(svc, agents[agent])
			case scopeOpStartA, scopeOpStartB:
				agent := strings.IndexRune("st", op)
				svc := running(stopStep)
				m.started(agent)
				w.starts(svc, agents[agent])
			case scopeOpVerdict:
				if m.verdicts++; m.verdicts > 2 {
					return // a third time the task goes to its owner, not back to its agents
				}
				svc := running(stopStep)
				m.dealt(0, true)
				w.verdict(svc)
			case scopeOpPass:
				w.passes(running(stopPass))
			case scopeOpRestart:
				shut()
				running(stopStep)
			}
		}
		for i, op := range ops + "xpxp" { // then everything settles: another manager, time, and once more
			if play(op); err == nil {
				err = check(i, op)
			}
			if err != nil {
				return
			}
		}
		for _, r := range m.said {
			if r.waits {
				err = fmt.Errorf("the model of %q is wrong: %q still waits after everything settled", ops, r.words)
			}
		}
	})
	return err
}

// Sequences the issue names (#48903), and ones in which a signal was once lost or told twice.
func TestWhatTwoAgentsSaidIsToldOnceKnownSequences(t *testing.T) {
	for _, c := range []struct {
		ops     string
		stopped bool
	}{
		{"", true},           // nothing happens: the stop is told
		{"ab", false},        // both report: both are told
		{"abA", false},       // the supervisor writes to the first: the second's blocked report is told
		{"abB", false},       // and to the second: the first's question is told
		{"bA", false},        // (found by the property below, as were the next two)
		{"aB", false},        // the same with the agents the other way round
		{"Bba", true},        // the first one's stop waits, the second is written to: the stop is told
		{"bA", true},         // the stop and the second's report wait, the first is written to: the report is told
		{"aB", true},         // the first's question and its stop wait, the second is written to: both are told
		{"abAxp", false},     // the manager ends after the message: the next one tells the second's report
		{"abxAxp", false},    // and when it ended before the message too
		{"abs", false},       // the first agent starts: the second's report is told
		{"abAs", false},      // after the supervisor wrote to it
		{"abt", false},       // the second starts: the first's question is told
		{"at", true},         // also while the first one's stop waits (found by the property below, while the fix was written)
		{"tat", true},        // and when its question comes between two starts of the second
		{"abv", false},       // a verdict deals with what both said
		{"abvab", false},     // and with nothing they say afterwards
		{"abpA", false},      // told already: a message afterwards brings nothing again
		{"aAa", false},       // what the first says after the message is told
		{"aAab", false},      // beside what the second says
		{"aAas", false},      // and its start may keep it: told at most once
		{"bAaBb", true},      // each written to in turn
		{"xxabsaxxb", false}, // restarts between everything
	} {
		name := strings.ReplaceAll(c.ops, "", " ")
		if c.stopped {
			name += "(stopped)"
		}
		t.Run(name, func(t *testing.T) {
			if err := playScopes(t, c.stopped, c.ops); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Whatever happens to a task with two agents (either reports, the supervisor writes to either, either starts, a
// verdict, time, restarts), the supervisor gets each thing an agent said at most once; it gets it unless it dealt
// with it by writing to that agent or by a verdict, or that agent's next turn started; and what it wrote to one agent
// never takes away what the other said.
func TestWhatTwoAgentsSaidIsToldOnce(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		stopped := rapid.Bool().Draw(rt, "stopped")
		ops := rapid.StringOfN(rapid.RuneFrom([]rune(scopeOps)), 1, 10, -1).Draw(rt, "ops")
		if err := playScopes(t, stopped, ops); err != nil {
			rt.Fatal(err)
		}
	})
}
