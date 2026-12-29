package taskapp

import (
	"slices"
	"sync"
	"time"
)

// TakenSends is when the node took each noted send that is out: a send of more to a task's agent is noted before it
// goes (Out), its computer answers (Took), and only after the bookkeeping of that answer, which waits for locks and
// writes, is the send's outcome settled (Done). What the send's supervisor dealt with is what the agent said before
// its computer took the message, so that moment is kept here and not read off the clock when the bookkeeping is over:
// a report the agent's new turn makes meanwhile is not from before the message (#48903). The zero value is ready.
type TakenSends struct {
	mu  sync.Mutex
	out map[[2]string][]*TakenSend
}

// TakenSend is one noted send that is out. A nil TakenSend was never noted as out: Done answers with the time it is
// asked at.
type TakenSend struct {
	owner *TakenSends
	agent [2]string
	at    time.Time
}

// Out notes that a send to session on machine is about to go.
func (t *TakenSends) Out(machine, session string) *TakenSend {
	s := &TakenSend{owner: t, agent: [2]string{machine, session}}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.out == nil {
		t.out = map[[2]string][]*TakenSend{}
	}
	t.out[s.agent] = append(t.out[s.agent], s)
	return s
}

// Took notes that machine answered a send with params (a session send's, which name the session under session_id) at
// at without an error: every send to that agent that is out and has no such moment yet was taken then. Two sends to
// one agent that are out together both get the earlier answer's moment, which never makes a cutoff later than it is.
func (t *TakenSends) Took(machine string, params any, at time.Time) {
	p, _ := params.(map[string]any)
	session, _ := p["session_id"].(string)
	if session == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.out[[2]string{machine, session}] {
		if s.at.IsZero() {
			s.at = at
		}
	}
}

// Done is the end of a noted send: it is out no longer, and the answer is when its computer took it, or now when no
// answer without an error was heard (it failed, or it went another way than a session send).
func (s *TakenSend) Done(now time.Time) time.Time {
	if s == nil {
		return now
	}
	t := s.owner
	t.mu.Lock()
	defer t.mu.Unlock()
	if left := slices.DeleteFunc(t.out[s.agent], func(o *TakenSend) bool { return o == s }); len(left) == 0 {
		delete(t.out, s.agent)
	} else {
		t.out[s.agent] = left
	}
	if s.at.IsZero() {
		return now
	}
	return s.at
}
