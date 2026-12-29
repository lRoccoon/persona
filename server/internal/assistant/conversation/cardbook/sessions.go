package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Sessions is the session list, whose own lock comes after Book's. Read holds it for the whole of fn, so what fn sees
// of several sessions, and the card it is deciding on, are of one moment. fn must not call Book.
type Sessions interface {
	Read(fn func(SessionStates))
}

// SessionStates are the facts of the session list a card is decided with.
type SessionStates interface {
	// Published is the state the apps were last told of session, and since when; false when none was.
	Published(machine, session string) (state string, at time.Time, ok bool)
	// OnTurn reports whether the node last listed session as working, or did before it became unknown.
	OnTurn(machine, session string) bool
	// PlanState is session's read-only mark and its last mode that was not plan mode.
	PlanState(machine, session string) (readOnly bool, mode string)
}

func isPublished(states SessionStates, machine, session, state string) bool {
	if machine == "" || session == "" {
		return false
	}
	now, _, ok := states.Published(machine, session)
	return ok && now == state
}

// WaitingOf are the IDs of the cards session waits on, and the state published for it, at one moment: a schedule that
// saw a card go before the state followed would take the session for free.
func (b *Book) WaitingOf(machine, session string, sessions Sessions) (ids []string, state string, at time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, c := range b.cards {
		if c.ix.SessionID == session {
			ids = append(ids, id)
		}
	}
	sessions.Read(func(states SessionStates) { state, at, ok = states.Published(machine, session) })
	return ids, state, at, ok
}

const (
	stateWorking  = proto.StateWorking
	stateNeedsYou = proto.StateNeedsYou
)
