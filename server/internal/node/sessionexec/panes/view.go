package panes

import (
	"iter"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
)

// View is what a PaneBook had at one moment: what is read from one View belongs together, and reading it takes no lock.
// Nothing in it changes any more, so it can be kept, but it does not say what the book has now: an operation that acts
// on what a caller read checks it again itself.
type View struct{ *state }

// state is all a PaneBook has. An operation changes a copy of it: a map, a set in one or a slice that a View may have is
// replaced, never changed in place.
type state struct {
	rows     map[string]paneRow  // by pane; an empty row is not kept
	attached map[string]attached // waiting row's id → the thread it became
	claims   map[string]string   // thread → the pane whose start has claimed it but not bound it yet
	starts   map[*Start]struct{} // the Codex starts under way

	agents    map[string]host.Agent // session id → the live agent the last scan committed
	onList    map[string]bool       // parked sessions shown on Claude's agents list
	lastPanes map[string]string     // session id → last pane it was seen in
	aliases   map[string]Alias      // fallback row id → the session its pane turned out to run

	agyLive    map[string]AgyRow          // session id → its row, for those of agents that are Antigravity's
	agyReports map[string]AgyReport       // pane → what its Antigravity hook said last
	agyBound   map[string]AgyBinding      // pane → the conversation last accepted for it
	agyCleared map[string]map[string]bool // pane → the conversations a clear of its session left behind

	hostRows  map[string][]host.Agent      // host kind → its agents in the last accepted answer
	hostAgy   map[string][]AgyRow          // host kind → those of hostRows that are Antigravity's
	agyRaw    map[string]map[string]string // host kind → pane → the Antigravity conversation it named itself
	layouts   map[string]Layout            // host kind → its spaces, slots and panes
	snapSeq   map[string]uint64            // host kind → sequence handed out by the last refresh start
	answerSeq map[string]uint64            // host kind → sequence of the answer last written into hostRows
	layoutSeq map[string]uint64            // host kind → sequence of the layout last written

	epoch        uint64 // engine switches; a refresh applies only when no switch happened meanwhile
	mergeGen     uint64 // numbers each merge of the hosts' rows as it is taken
	committedGen uint64 // newest merge written into the active rows
	judged       uint64 // moves with everything a scan judges by: bindings, waiting rows, starts and active rows
}

// with is m with v at k, in a new map.
func with[K comparable, V any](m map[K]V, k K, v V) map[K]V {
	next := make(map[K]V, len(m)+1)
	maps.Copy(next, m)
	next[k] = v
	return next
}

// without is m without what gone picks: m itself when that is nothing.
func without[K comparable, V any](m map[K]V, gone func(k K, v V) bool) map[K]V {
	for k, v := range m {
		if gone(k, v) {
			next := maps.Clone(m)
			maps.DeleteFunc(next, gone)
			return next
		}
	}
	return m
}

func withoutKey[K comparable, V any](m map[K]V, key K) map[K]V {
	return without(m, func(k K, _ V) bool { return k == key })
}

func (s *state) put(pane string, r paneRow) {
	if r == s.rows[pane] {
		return
	}
	s.judged++
	if r == (paneRow{}) {
		s.rows = withoutKey(s.rows, pane)
		return
	}
	s.rows = with(s.rows, pane, r)
}

func (s *state) set(pane, session string) {
	r := s.rows[pane]
	r.session = session
	s.put(pane, r)
}

// Session is the session bound to pane, "" for none.
func (s *state) Session(pane string) string { return s.rows[pane].session }

// PaneOf is the pane bound to session, "" for none. Of several (a scan's rename) it is first if that is one, else the
// lowest.
func (s *state) PaneOf(session, first string) (pane string) {
	for p, r := range s.rows {
		if session != "" && r.session == session && (p == first || pane == "" || pane != first && p < pane) {
			pane = p
		}
	}
	return pane
}

// All goes through the bindings, pane and session.
func (s *state) All() iter.Seq2[string, string] {
	return func(yield func(pane, session string) bool) {
		for pane, r := range s.rows {
			if r.session != "" && !yield(pane, r.session) {
				return
			}
		}
	}
}

// Wait is the waiting row of pane, nil for none.
func (s *state) Wait(pane string) *Wait { return s.rows[pane].wait }

// WaitByID is the waiting row that has id, nil for none. Compare it with the row in hand to know that one still waits.
func (s *state) WaitByID(id string) *Wait {
	for _, r := range s.rows {
		if r.wait != nil && r.wait.id == id {
			return r.wait
		}
	}
	return nil
}

// Waits are the rows waiting, in no order.
func (s *state) Waits() []*Wait {
	var waits []*Wait
	for _, r := range s.rows {
		if r.wait != nil {
			waits = append(waits, r.wait)
		}
	}
	return waits
}

// Counts are how many panes have a waiting row, and how many starts are under way.
func (s *state) Counts() (waiting, starting int) {
	for _, r := range s.rows {
		if r.wait != nil {
			waiting++
		}
	}
	return waiting, len(s.starts)
}

// Attached is the thread the waiting row id became, "" while it waits and for any other id.
func (s *state) Attached(id string) string { return s.attached[id].thread }

// Manuals goes through the threads attached to a Codex the user opened, pane and thread.
func (s *state) Manuals() iter.Seq2[string, string] {
	return func(yield func(pane, thread string) bool) {
		for pane, r := range s.rows {
			if r.manual != "" && !yield(pane, r.manual) {
				return
			}
		}
	}
}

// Starting says whether a Codex start is opening pane.
func (s *state) Starting(pane string) bool {
	for start := range s.starts {
		if start.pane == pane {
			return true
		}
	}
	return false
}

// Claimed says whether a start has claimed thread.
func (s *state) Claimed(thread string) bool { _, claimed := s.claims[thread]; return claimed }

func (s *state) claimedElsewhere(pane, thread string) bool {
	owner, claimed := s.claims[thread]
	return claimed && owner != pane
}

// Agent is the live agent of session id, the zero value when absent.
func (s *state) Agent(id string) host.Agent { return s.agents[id] }

// AgentOK reports whether session id has a live row.
func (s *state) AgentOK(id string) (host.Agent, bool) {
	a, ok := s.agents[id]
	return a, ok
}

// Agents goes through the committed live rows, session id and agent.
func (s *state) Agents() iter.Seq2[string, host.Agent] { return maps.All(s.agents) }

// AgentIn says whether pane has a live row.
func (s *state) AgentIn(pane string) bool {
	for _, a := range s.agents {
		if a.PaneID == pane {
			return true
		}
	}
	return false
}

// AgentCount is the number of committed live rows.
func (s *state) AgentCount() int { return len(s.agents) }

// AgentsSnapshot is a copy of the live rows for a caller that changes it. The map is never nil, matching the empty table
// a node starts with before its first scan.
func (s *state) AgentsSnapshot() map[string]host.Agent {
	if s.agents == nil {
		return map[string]host.Agent{}
	}
	return maps.Clone(s.agents)
}

// OnAgentsList reports whether session id is a parked row shown on Claude's agents list.
func (s *state) OnAgentsList(id string) bool { return s.onList[id] }

// OnAgentsListSnapshot is a copy of the list markers for a caller that changes it.
func (s *state) OnAgentsListSnapshot() map[string]bool { return maps.Clone(s.onList) }

// LastPane is the last pane session id was seen live in, "" when none.
func (s *state) LastPane(id string) string { return s.lastPanes[id] }

// LastPanesKnown reports whether any scan has committed a last-pane table since the last engine reset.
func (s *state) LastPanesKnown() bool { return s.lastPanes != nil }

// Alias resolves a fallback row id to the session its pane turned out to run.
func (s *state) Alias(id string) (session string, ok bool) {
	a, ok := s.aliases[id]
	return a.id, ok
}

// Epoch is the engine generation.
func (s *state) Epoch() uint64 { return s.epoch }

// SnapSeq is the sequence last handed out for kind.
func (s *state) SnapSeq(kind string) uint64 { return s.snapSeq[kind] }

// MergeGen is the generation last taken.
func (s *state) MergeGen() uint64 { return s.mergeGen }

// CommittedGen is the generation last committed.
func (s *state) CommittedGen() uint64 { return s.committedGen }

// HostAgents goes through every host's kept rows.
func (s *state) HostAgents() iter.Seq[host.Agent] {
	return func(yield func(host.Agent) bool) {
		for _, rows := range s.hostRows {
			for _, a := range rows {
				if !yield(a) {
					return
				}
			}
		}
	}
}

// HostAgentsOf goes through one host's kept rows.
func (s *state) HostAgentsOf(kind string) iter.Seq[host.Agent] {
	return slices.Values(s.hostRows[kind])
}

// HostAnswered reports whether kind has a kept answer.
func (s *state) HostAnswered(kind string) bool { _, ok := s.hostRows[kind]; return ok }

// AnyHostAnswered reports whether any host has a kept answer.
func (s *state) AnyHostAnswered() bool { return len(s.hostRows) > 0 }

// AgyRawForPane goes through the raw agy conversation each host reported for pane.
func (s *state) AgyRawForPane(pane string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, byPane := range s.agyRaw {
			if !yield(byPane[pane]) {
				return
			}
		}
	}
}

// LayoutOf is the layout of one host, false when it has none.
func (s *state) LayoutOf(kind string) (Layout, bool) {
	l, ok := s.layouts[kind]
	return l, ok
}

// Layouts goes through every kept layout, kind and layout.
func (s *state) Layouts() iter.Seq2[string, Layout] { return maps.All(s.layouts) }

// AllLayoutPanes goes through every usable pane of every layout.
func (s *state) AllLayoutPanes() iter.Seq[host.Agent] {
	return func(yield func(host.Agent) bool) {
		for _, l := range s.layouts {
			for _, p := range l.panes {
				if !yield(p) {
					return
				}
			}
		}
	}
}

// HasLayout reports whether any host has a layout.
func (s *state) HasLayout() bool { return len(s.layouts) > 0 }
