package readonlyreport

import (
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

// Holder is a node's registry of grants, made when a grant is first bound or ended and not before: a node that never made
// one answers an old token differently. The zero value holds none.
type Holder struct{ registry atomic.Pointer[Registry] }

// Get is the registry, nil when none was made.
func (h *Holder) Get() *Registry { return h.registry.Load() }

// Set has h hold r, the registry that the connections of a process share.
func (h *Holder) Set(r *Registry) { h.registry.Store(r) }

// Make is the registry, made now if there was none.
func (h *Holder) Make() *Registry {
	if r := h.registry.Load(); r != nil {
		return r
	}
	h.registry.CompareAndSwap(nil, New())
	return h.registry.Load()
}

// paneGrants is the registry as panes.PaneBook takes it.
type paneGrants struct {
	holder *Holder
	life   Life // nil: does not end
}

// NewPaneGrants is the grants for an operation that binds, moves or ends those of a pane.
func NewPaneGrants(h *Holder) panes.GrantStore { return paneGrants{holder: h} }

// NewWaitGrants is NewPaneGrants for the connection life (nil: one that does not end), which changes nothing once it is over.
func NewWaitGrants(h *Holder, life Life) panes.GrantStore { return paneGrants{holder: h, life: life} }

// Sweeping is what a sweep or a check knows besides the panes, gathered before the book's lock is taken: finding it out
// takes other locks.
type Sweeping struct {
	life         Life
	resolved     CodexSessions
	stateLoading bool
	stateReady   <-chan struct{}
	hosts        *host.Registry
}

// NewSweeping is for the connection life (nil: one that does not end), whose session records are being loaded or were
// ready with stateReady (nil: they are), with the Codex rows resolved and the terminal hosts registered.
func NewSweeping(life Life, resolved CodexSessions, stateLoading bool, stateReady <-chan struct{}, hosts *host.Registry) Sweeping {
	return Sweeping{life: life, resolved: resolved, stateLoading: stateLoading, stateReady: stateReady, hosts: hosts}
}

// sweepingGrants is paneGrants for a scan and for the other operations that sweep.
type sweepingGrants struct {
	paneGrants
	by Sweeping
}

// NewSweepingGrants is the grants in h, swept by what s knows.
func NewSweepingGrants(h *Holder, s Sweeping) panes.GrantSweep {
	return sweepingGrants{paneGrants: paneGrants{holder: h, life: s.life}, by: s}
}

// Presence is what runs where by now, for s to judge grants by.
func (s Sweeping) Presence(now panes.View) Presence {
	waiting, starting := now.Counts()
	return BuildPresenceWithWaiting(now.Session, now.AgentsSnapshot(), now.Starting, func(pane string) string { return now.Wait(pane).ID() }, false).
		WithNodeReadiness(s.stateLoading, s.stateReady, now.CommittedGen(), waiting, starting, now.AnyHostAnswered(), now.HostAnswered, s.hosts).
		WithCodexSessions(s.resolved)
}

func (g paneGrants) Bind(token, pane, session string, waiting bool) bool {
	return g.holder.Make().Bind(token, pane, session, waiting)
}
func (g paneGrants) RebindPane(pane, from, to string) {
	g.holder.Make().RebindPane(pane, from, to, g.life)
}
func (g paneGrants) RevokePane(pane string)   { g.holder.Make().RevokePane(pane, g.life) }
func (g sweepingGrants) Sweep(now panes.View) { g.holder.Get().Prune(g.by.Presence(now), g.life) }
func (g paneGrants) Save()                    { g.holder.Get().Save() }

// PaneCheck is the check of one grant for an RPC of kind, as panes.PaneBook takes it.
type PaneCheck struct {
	registry        *Registry
	token, kind     string
	sweeping        Sweeping
	view            GrantView
	status, refusal string
}

// NewPaneCheck is the check of token in r for an RPC of kind.
func NewPaneCheck(r *Registry, token, kind string, s Sweeping) *PaneCheck {
	return &PaneCheck{registry: r, token: token, kind: kind, sweeping: s}
}

func (c *PaneCheck) Judge(now panes.View) {
	c.view, c.status, c.refusal = c.registry.Access(c.token, c.sweeping.Presence(now), c.kind)
}
func (c *PaneCheck) Save() { c.registry.Save() }

// Answer is what the check came to, as Access has it.
func (c *PaneCheck) Answer() (view GrantView, status, refusal string) {
	return c.view, c.status, c.refusal
}
