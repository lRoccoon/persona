package readonlyreport

import (
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Presence is one Node generation's host state a bound grant is checked
// against. It holds read-only references owned by the caller.
type Presence struct {
	bound         func(pane string) string
	waiting       map[string]string
	waitingFn     func(string) string
	agents        map[string]host.Agent
	starting      func(pane string) bool
	ready         bool
	hostReady     func(pane string) bool
	codexIdentity func(id string, a host.Agent) (session string, resolved bool)
}

func BuildPresence(panes map[string]string, waiting map[string]string, agents map[string]host.Agent, starting map[string]bool, ready bool) Presence {
	return Presence{bound: func(pane string) string { return panes[pane] }, waiting: waiting, agents: agents, starting: func(pane string) bool { return starting[pane] }, ready: ready}
}

// BuildPresenceWithWaiting builds a presence whose binding, waiting row and
// start lookups read the caller's state while the caller's Node lock is held.
func BuildPresenceWithWaiting(bound func(pane string) string, agents map[string]host.Agent, starting func(pane string) bool, waiting func(string) string, ready bool) Presence {
	return Presence{bound: bound, agents: agents, starting: starting, waitingFn: waiting, ready: ready}
}

// WithHostReadiness makes readiness depend on the terminal host owning a pane,
// so a partial reconnect snapshot judges only hosts that have answered.
func (p Presence) WithHostReadiness(fn func(pane string) bool) Presence {
	p.hostReady = fn
	return p
}

// WithCodexSessions supplies the Persona session each Codex row was resolved to beforehand.
func (p Presence) WithCodexSessions(resolved CodexSessions) Presence {
	p.codexIdentity = resolved.session
	return p
}

// ReadyFor reports whether enough host state is available to judge pane.
func (p Presence) ReadyFor(pane string) bool {
	if p.hostReady != nil {
		return p.hostReady(pane)
	}
	return p.ready
}

// PresenceReady reports whether a Node generation has enough host state to
// judge grants: state loaded and either a committed host snapshot or live
// rows already present in tests. A generation still catching up is pending.
func PresenceReady(stateLoading bool, stateReady <-chan struct{}, agentsCommitted uint64, agents, waiting, starting int) bool {
	if stateLoading {
		return false
	}
	if stateReady != nil {
		select {
		case <-stateReady:
		default:
			return false
		}
	}
	return agentsCommitted > 0 || agents > 0 || waiting > 0 || starting > 0
}

// SessionLive reports whether session still owns pane with a live Codex agent
// (or an explicitly allowed still-unidentified startup window). A different
// identified Codex session in the pane is never live for the old grant.
func SessionLive(session, pane string, p Presence) bool {
	live, _ := sessionLive(session, pane, p)
	return live
}

// sessionLive is SessionLive, and whether that is known: it is not while it depends
// on a Codex row that is not resolved. What ends the grant whatever that row runs
// still ends it: another binding or waiting row, another identified session in the
// pane, or the session's row elsewhere.
func sessionLive(session, pane string, p Presence) (live, known bool) {
	if session == "" || pane == "" || p.bound(pane) != session {
		return false, true
	}
	waiting := p.waiting[pane]
	if p.waitingFn != nil {
		waiting = p.waitingFn(pane)
	}
	if waiting != "" {
		return waiting == session, true
	}
	matched, unresolved := false, false
	for id, a := range p.agents {
		if a.PaneID != pane || a.Agent != "codex" || codexask.IsWaitID(id) {
			continue
		}
		sid, resolved := identifiedCodexSession(id, a, p.codexIdentity)
		if !resolved {
			unresolved = true
			continue
		}
		if sid == "" {
			continue
		}
		if sid != session {
			return false, true
		}
		matched = true
	}
	if codexask.IsWaitID(session) {
		return false, true // a placeholder is live only through its waiting row
	}
	own, listed := p.agents[session]
	if listed && own.PaneID != pane {
		return false, true
	}
	if unresolved {
		return false, false
	}
	return listed || matched || p.starting != nil && p.starting(pane), true
}

func identifiedCodexSession(id string, a host.Agent, resolve func(string, host.Agent) (string, bool)) (string, bool) {
	if resolve != nil {
		return resolve(id, a)
	}
	if reported := a.SessionID(); reported != "" {
		return reported, true
	}
	return plainCodexSession(id, a)
}

// WithNodeReadiness applies Node-level snapshot readiness and per-terminal-host readiness to p.
func (p Presence) WithNodeReadiness(stateLoading bool, stateReady <-chan struct{}, committed uint64, waitingRows, startingRows int, anyAnswered bool, answered func(kind string) bool, hosts *host.Registry) Presence {
	ready := PresenceReady(stateLoading, stateReady, committed, len(p.agents), waitingRows, startingRows)
	p.ready = ready
	p.hostReady = func(pane string) bool {
		if stateLoading {
			return false
		}
		if stateReady != nil {
			select {
			case <-stateReady:
			default:
				return false
			}
		}
		if !anyAnswered {
			return ready
		}
		kind := host.ParsePane(pane).Kind
		if answered(kind) {
			return true
		}
		return hosts == nil || hosts.Get(kind) == nil
	}
	return p
}

// CodexPanePublicID resolves the Persona public ID for a native Codex thread reported in pane, or returns raw.
func CodexPanePublicID(pane, raw string, noRegistry bool, legacy, base string, paneHome func(string) string,
	source func(id string) (home, thread string, ok bool), publicID func(home, raw string) string,
	homes func(pane string) []string, exists func(home, raw string) bool) string {
	if noRegistry || raw == "" {
		return raw
	}
	if source != nil {
		if home, thread, ok := source(raw); ok && codexhome.SourceID(home, thread, legacy) == raw {
			return raw
		}
	}
	home := codexhome.CanonicalHome(paneHome(pane), base, nil)
	if homes != nil && exists != nil && !strings.HasPrefix(raw, "c0de-") && !exists(home, raw) {
		for _, candidate := range homes(pane) {
			if h := codexhome.CanonicalHome(candidate, base, nil); h != "" && h != home && exists(h, raw) {
				home = h
				break
			}
		}
	}
	if pub := publicID(home, raw); pub != "" && pub != raw {
		return pub
	}
	return raw
}

// ResolveCodexSession normalizes a live Codex row to the Persona public session ID. known reports whether public maps to reported; publicFor resolves a reported thread for a pane.
func ResolveCodexSession(id string, a host.Agent, known func(public, reported string) bool, publicFor func(pane, reported string) string) string {
	if session, plain := plainCodexSession(id, a); plain {
		return session
	}
	reported := a.SessionID()
	if known != nil && known(id, reported) {
		return id
	}
	if publicFor != nil {
		if pub := publicFor(a.PaneID, reported); pub != "" {
			return pub
		}
	}
	return reported
}

// NormalizeCodexThread returns the public thread ID for a wait-row promotion, or "" for empty/placeholder/invalid IDs.
func NormalizeCodexThread(pane, thread string, publicFor func(pane, raw string) string) string {
	if thread == "" || codexask.IsWaitID(thread) || !nodeclient.ValidSessionID(thread) {
		return ""
	}
	if publicFor != nil {
		if pub := publicFor(pane, thread); pub != "" {
			return pub
		}
	}
	return thread
}
