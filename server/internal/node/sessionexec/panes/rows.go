package panes

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
)

// Alias is a fallback row id and the pane it was the row of.
type Alias struct {
	id   string
	pane string
}

// NewAlias builds a fallback alias for session id on pane.
func NewAlias(id, pane string) Alias { return Alias{id: id, pane: pane} }

// heardOf is what the scan heard of the thread of the row w.
type heardOf struct {
	w *Wait
	heard
}

type relabel struct{ pane, newID string }

type newAlias struct {
	old   string
	alias Alias
}

// ScanPlan is the change of who runs where that a scan came to by judging one View. Its tables replace the committed
// ones whole; the renames, aliases and waiting rows apply with them.
type ScanPlan struct {
	judged     uint64
	epoch, gen uint64
	agents     map[string]host.Agent
	onList     map[string]bool
	relabels   []relabel
	aliases    []newAlias
	waits      []*Wait
	heard      []heardOf
	agy        AgyScan
}

// NewScanPlan starts the plan of the scan of merge gen (0: of none), begun at epoch and judged by v. It replaces the
// active rows and agents-list markers whole, and ends what agy and the rows do not bear out of the Antigravity panes. The
// plan takes the two tables over.
func NewScanPlan(v View, epoch, gen uint64, agents map[string]host.Agent, onList map[string]bool, agy AgyScan) ScanPlan {
	return ScanPlan{judged: v.judged, epoch: epoch, gen: gen, agents: agents, onList: onList, agy: agy}
}

// WithRelabel has pane bound to newID. The grant of the pane stays for the sweep of the same commit to judge.
func (p ScanPlan) WithRelabel(pane, newID string) ScanPlan {
	p.relabels = append(p.relabels, relabel{pane: pane, newID: newID})
	return p
}

// WithAlias has requests that name the fallback row old reach alias.
func (p ScanPlan) WithAlias(old string, alias Alias) ScanPlan {
	p.aliases = append(p.aliases, newAlias{old: old, alias: alias})
	return p
}

// WithManualWait gives w's pane to w, a Codex the user opened. The scan saw no session bound to the pane, so there is no
// grant to end.
func (p ScanPlan) WithManualWait(w *Wait) ScanPlan {
	p.waits = append(p.waits, w)
	return p
}

// WithHeard keeps for w the threads that the scan heard its pane's Codex named by, as Threads returns them, if w still
// waits when the scan commits.
func (p ScanPlan) WithHeard(w *Wait, reported, titled string) ScanPlan {
	p.heard = append(p.heard, heardOf{w: w, heard: heard{reported: reported, titled: titled}})
	return p
}

// ScanOutcome is how CommitScan ended. Only a committed scan changed anything.
type ScanOutcome struct{ v uint8 }

var (
	ScanCommitted     = ScanOutcome{0}
	ScanStale         = ScanOutcome{1} // what it was judged by has changed: judge again by a new View
	ScanBehind        = ScanOutcome{2} // a newer merge was written already
	ScanEngineChanged = ScanOutcome{3} // the hosts were switched since it began
)

// CommitScan applies plan in one call: the merge generation, waiting rows, renames, aliases, manual threads that do not
// run any more, the Antigravity panes, the active rows with their list markers and last panes, and the sweep of the
// grants that all this does not bear out.
//
// Only a newer merge already written wins over the scan. One still running does not: dropped for it, this refresh's caller
// would read the agents from before both (#17826).
func (b *PaneBook) CommitScan(grants GrantSweep, plan ScanPlan) ScanOutcome {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	switch now := b.view(); {
	case now.epoch != plan.epoch:
		return ScanEngineChanged
	case plan.gen != 0 && plan.gen < now.committedGen:
		return ScanBehind
	case now.judged != plan.judged:
		return ScanStale
	}
	s := b.edit()
	s.commitMerge(plan.gen)
	s.sweepAgy(plan.agents, plan.agy)
	for _, w := range plan.waits {
		s.addWait(w)
	}
	for _, h := range plan.heard {
		if s.Wait(h.w.pane) == h.w {
			h.w.NoteThreads(h.reported, h.titled)
		}
	}
	for _, r := range plan.relabels {
		s.set(r.pane, r.newID)
	}
	for _, a := range plan.aliases {
		s.aliases = with(s.aliases, a.old, a.alias)
	}
	for pane, thread := range (View{s}).Manuals() {
		if plan.agents[thread].PaneID != pane {
			s.dropManual(grants, pane)
		}
	}
	live := make(map[string]bool, len(plan.agents))
	for _, a := range plan.agents {
		live[a.PaneID] = true
	}
	s.aliases = without(s.aliases, func(_ string, a Alias) bool { return !live[a.pane] }) // nothing left to point at
	last := make(map[string]string, len(s.lastPanes)+len(plan.agents))
	maps.Copy(last, s.lastPanes)
	for id, a := range plan.agents {
		last[id] = a.PaneID
	}
	s.agents, s.onList, s.lastPanes = plan.agents, plan.onList, last
	s.judged++
	grants.Sweep(View{s})
	return ScanCommitted
}

// forgetRows removes the live rows, list markers and aliases of pane.
func (s *state) forgetRows(pane string) {
	s.removeRows(func(a host.Agent) bool { return a.PaneID == pane })
	s.aliases = without(s.aliases, func(_ string, a Alias) bool { return a.pane == pane })
}

// removeKindAgents deletes the live rows and list markers whose pane is of one of kinds.
func (s *state) removeKindAgents(kinds []string) {
	s.removeRows(func(a host.Agent) bool { return slices.Contains(kinds, host.ParsePane(a.PaneID).Kind) })
}

func (s *state) removeRows(gone func(a host.Agent) bool) {
	removed := map[string]bool{}
	for id, a := range s.agents {
		if gone(a) {
			removed[id] = true
		}
	}
	s.agents = without(s.agents, func(id string, _ host.Agent) bool { return removed[id] })
	s.agyLive = without(s.agyLive, func(id string, _ AgyRow) bool { return removed[id] })
	s.onList = without(s.onList, func(id string, _ bool) bool { return removed[id] })
	s.judged++
}

// clearRows resets the live rows, list markers, last panes and the Antigravity state.
func (s *state) clearRows() {
	s.agents, s.onList, s.lastPanes = nil, nil, nil
	s.agyLive, s.agyReports, s.agyBound, s.agyCleared = nil, nil, nil, nil
	s.judged++
}

// RemoveAgentIfPane deletes session's row only while it is in pane, and reports whether it did. It touches only the live
// row, as the failed-start cleanup did; the agents-list table is left for the scan that replaces it.
func (b *PaneBook) RemoveAgentIfPane(session, pane string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a, ok := b.view().AgentOK(session); !ok || a.PaneID != pane {
		return false
	}
	s := b.edit()
	s.agents, s.agyLive = withoutKey(s.agents, session), withoutKey(s.agyLive, session)
	s.judged++
	return true
}

// moveWaitingRow moves the live row of w, which was promoted, to its thread, and its list marker with it.
func (s *state) moveWaitingRow(w *Wait, thread string) {
	row, ok := s.agents[w.id]
	if !ok || row.PaneID != w.pane {
		return
	}
	agents := withoutKey(s.agents, w.id)
	if _, exists := agents[thread]; !exists {
		agents = with(agents, thread, row)
	}
	s.agents = agents
	if s.onList[w.id] {
		s.onList = with(withoutKey(s.onList, w.id), thread, true)
	}
	s.judged++
}

// SeededForTest is a book with these bindings, live rows and list markers. It is the test seeding entry for white-box
// node tests; production writes go through the named operations.
func SeededForTest(bound map[string]string, agents map[string]host.Agent, onList map[string]bool) PaneBook {
	s := &state{agents: agents, onList: onList}
	for pane, session := range bound {
		if session != "" {
			s.set(pane, session)
		}
	}
	return PaneBook{now: s}
}

// SetLastPanesForTest replaces the last-pane table directly for white-box tests.
func (b *PaneBook) SetLastPanesForTest(panes map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.edit().lastPanes = panes
}

// RegisterAliasForTest sets a fallback alias directly for white-box tests, without scan cleanup.
func (b *PaneBook) RegisterAliasForTest(old, id, pane string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.aliases = with(s.aliases, old, NewAlias(id, pane))
}
