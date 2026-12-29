package readonlyreport

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// codexRow is one Codex row as its host reported it. A row whose ID, pane or thread changed since is another key.
type codexRow struct{ id, pane, reported string }

// CodexSessions is the public session of each Codex row, resolved before the sweep or check that reads it: resolving
// locks the Codex registry and looks for files, which neither may do under a lock. It is good for one of them. A row
// it does not have is unresolved, and says neither that a grant is alive nor that it ended. The zero value has none.
type CodexSessions struct{ byRow map[codexRow]string }

// ResolveCodex resolves those of rows that run in a pane with a grant. The caller holds no lock that resolve takes.
func (r *Registry) ResolveCodex(rows map[string]host.Agent, resolve func(id string, a host.Agent) string) CodexSessions {
	if r == nil {
		return CodexSessions{}
	}
	granted := map[string]bool{}
	r.mu.Lock()
	for _, g := range r.grants {
		granted[g.pane] = true
	}
	r.mu.Unlock()
	byRow := map[codexRow]string{}
	for id, a := range rows {
		if a.Agent != "codex" || a.PaneID == "" || !granted[a.PaneID] {
			continue
		}
		if _, plain := plainCodexSession(id, a); !plain {
			byRow[codexRow{id: id, pane: a.PaneID, reported: a.SessionID()}] = resolve(id, a)
		}
	}
	return CodexSessions{byRow: byRow}
}

func (s CodexSessions) session(id string, a host.Agent) (session string, resolved bool) {
	if session, plain := plainCodexSession(id, a); plain {
		return session, true
	}
	session, resolved = s.byRow[codexRow{id: id, pane: a.PaneID, reported: a.SessionID()}]
	return session, resolved
}

// plainCodexSession is the session of a row that says it by itself, "" for a row of no known session. plain is false
// when the host names another thread than the row's ID: only the Codex registry knows whether they are one session.
func plainCodexSession(id string, a host.Agent) (session string, plain bool) {
	reported := a.SessionID()
	switch {
	case codexask.IsWaitID(id):
		return "", true
	case reported == "":
		if nodeclient.ValidSessionID(id) {
			return id, true
		}
		return "", true
	}
	return id, reported == id
}
