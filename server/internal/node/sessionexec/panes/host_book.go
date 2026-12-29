package panes

import (
	"errors"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Layout is one host's space and slot names plus the usable panes of its last snapshot. Its maps never change and leave
// only through the read methods.
type Layout struct {
	spaces    map[string]host.Space
	slots     map[string]host.Slot
	panes     []host.Agent
	paneIndex map[string]int
	at        time.Time
}

// NewLayout takes ownership of the snapshot's maps and rows.
func NewLayout(spaces map[string]host.Space, slots map[string]host.Slot, panes []host.Agent, paneIndex map[string]int, at time.Time) Layout {
	return Layout{spaces: spaces, slots: slots, panes: panes, paneIndex: paneIndex, at: at}
}

// At is when the snapshot was taken.
func (l Layout) At() time.Time { return l.at }

// Space is the named workspace, false when the snapshot has none.
func (l Layout) Space(id string) (host.Space, bool) {
	s, ok := l.spaces[id]
	return s, ok
}

// Slot is the named slot, false when the snapshot has none.
func (l Layout) Slot(id string) (host.Slot, bool) {
	t, ok := l.slots[id]
	return t, ok
}

// PaneIndex is the pane's place in its slot, false when the host does not say.
func (l Layout) PaneIndex(pane string) (int, bool) {
	i, ok := l.paneIndex[pane]
	return i, ok
}

// SpaceCount is how many workspaces the layout has.
func (l Layout) SpaceCount() int { return len(l.spaces) }

// PaneCount is how many usable panes the layout has.
func (l Layout) PaneCount() int { return len(l.panes) }

// Spaces goes through the workspaces, id and value.
func (l Layout) Spaces() iter.Seq2[string, host.Space] { return maps.All(l.spaces) }

// SpaceValues goes through the workspaces.
func (l Layout) SpaceValues() iter.Seq[host.Space] { return maps.Values(l.spaces) }

// SlotValues goes through the slots.
func (l Layout) SlotValues() iter.Seq[host.Slot] { return maps.Values(l.slots) }

// Panes goes through the usable panes.
func (l Layout) Panes() iter.Seq[host.Agent] { return slices.Values(l.panes) }

var (
	// ErrEngineChanged: the hosts were switched since the refresh began, so its answers are the old engine's.
	ErrEngineChanged = errors.New("the engine changed during the refresh")
	// ErrSuperseded: a newer refresh of the same host has begun.
	ErrSuperseded = errors.New("a newer refresh of the host has begun")
)

// BeginRefresh takes the engine epoch and a fresh snapshot sequence for every target kind, in target order. A refresh
// that outlives an engine switch or a newer sequence must not write its answer.
func (b *PaneBook) BeginRefresh(kinds ...string) (epoch uint64, seqs []uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	seqs = make([]uint64, len(kinds))
	for i, kind := range kinds {
		seqs[i] = s.nextSnapSeq(kind)
	}
	return s.epoch, seqs
}

// HostAnswer is what one host said in a refresh.
type HostAnswer struct {
	kind   string
	seq    uint64
	agents []host.Agent
	agy    []AgyRow
	agyRaw map[string]string
}

// NewHostAnswer is the answer of the host kind to the snapshot seq. agy are those of agents that are Antigravity's, and
// agyRaw is the conversation the host named itself for each of their panes. The answer takes all of it over.
func NewHostAnswer(kind string, seq uint64, agents []host.Agent, agy []AgyRow, agyRaw map[string]string) HostAnswer {
	return HostAnswer{kind: kind, seq: seq, agents: agents, agy: agy, agyRaw: agyRaw}
}

// AcceptAnswers writes the answers of a refresh begun at epoch, and takes the next merge generation with the union of
// every host's kept rows. An answer older than the one kept is not written, but the merge is taken all the same (#17826).
// exact: every answer has to be to the newest snapshot begun of its host. On an error nothing changes.
func (b *PaneBook) AcceptAnswers(epoch uint64, answers []HostAnswer, exact bool) (gen uint64, union []host.Agent, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.view()
	if now.epoch != epoch {
		return 0, nil, ErrEngineChanged
	}
	for _, a := range answers {
		if exact && a.seq != now.snapSeq[a.kind] {
			return 0, nil, ErrSuperseded
		}
	}
	s := b.edit()
	for _, a := range answers {
		s.acceptAnswer(a)
	}
	gen, union = s.beginMerge()
	return gen, union, nil
}

// AcceptLayout writes the layout of a refresh begun at epoch when its sequence is not older than that of the one kept,
// and returns ErrEngineChanged when the hosts were switched since. Sequence 0 writes without moving the sequence, as a
// snapshot taken outside a numbered refresh does.
func (b *PaneBook) AcceptLayout(epoch uint64, kind string, seq uint64, l Layout) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.view().epoch != epoch {
		return ErrEngineChanged
	}
	b.edit().acceptLayout(kind, seq, l)
	return nil
}

// SwitchHosts ends what belongs to the hosts of the engine before: their rows and layouts, the live rows and the
// Antigravity state, and the grants whose session does not run any more. The bindings and waiting rows stay.
func (b *PaneBook) SwitchHosts(grants GrantSweep) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.switchHosts()
	s.clearRows()
	grants.Sweep(View{s})
}

// RemoveHosts ends what belongs to the hosts of kinds, which are registered no more, with the grants whose session ran
// there. A refresh still asking them does not bring them back.
func (b *PaneBook) RemoveHosts(grants GrantSweep, kinds []string) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.removeHosts(kinds)
	s.removeKindAgents(kinds)
	s.removeAgyKinds(kinds)
	grants.Sweep(View{s})
}

// RemoveBotmux is RemoveHosts for botmux turned off. Its layout stays, and what a clear left behind in its panes.
func (b *PaneBook) RemoveBotmux(grants GrantSweep) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.removeBotmux()
	s.removeKindAgents([]string{host.Botmux})
	grants.Sweep(View{s})
}

// acceptAnswer writes one host's answer when its sequence is not older than that of the answer kept. A newer snapshot of
// the host stays (#2133).
func (s *state) acceptAnswer(a HostAnswer) {
	if a.seq < s.answerSeq[a.kind] {
		return
	}
	s.answerSeq = with(s.answerSeq, a.kind, a.seq)
	s.hostRows = with(s.hostRows, a.kind, a.agents)
	s.hostAgy = with(s.hostAgy, a.kind, a.agy)
	s.agyRaw = with(s.agyRaw, a.kind, a.agyRaw)
}

func (s *state) acceptLayout(kind string, seq uint64, l Layout) {
	if seq != 0 && seq < s.layoutSeq[kind] {
		return
	}
	if seq > 0 {
		s.layoutSeq = with(s.layoutSeq, kind, seq)
	}
	s.layouts = with(s.layouts, kind, l)
}

func (s *state) beginMerge() (gen uint64, union []host.Agent) {
	s.mergeGen++
	return s.mergeGen, slices.Concat(slices.Collect(maps.Values(s.hostRows))...)
}

// commitMerge accepts gen only when it is not behind the committed merge. A merge still running does not fence a newer
// one: only a merge already written does (#17826). gen 0 is a scan of no merge, which takes no fence.
func (s *state) commitMerge(gen uint64) bool {
	if gen == 0 {
		return true
	}
	if gen < s.committedGen {
		return false
	}
	s.committedGen = gen
	return true
}

// forgetHostPane removes pane from its host's rows and advances the snapshot and merge fences, so an old scan cannot
// write it back. The pane's layout and raw observation stay: a shell-only exit keeps the terminal in the layout.
func (s *state) forgetHostPane(pane string) (seq uint64) {
	kind := host.ParsePane(pane).Kind
	if rows, ok := s.hostRows[kind]; ok {
		s.hostRows = with(s.hostRows, kind, withoutPane(rows, pane))
		s.hostAgy = with(s.hostAgy, kind, slices.DeleteFunc(slices.Clone(s.hostAgy[kind]), func(r AgyRow) bool { return r.pane == pane }))
	}
	seq = s.nextSnapSeq(kind)
	s.answerSeq = with(s.answerSeq, kind, seq)
	s.mergeGen++
	s.committedGen = s.mergeGen
	return seq
}

// evictHostPane is forgetHostPane for a pane that is gone, with all of its observation and every fence.
func (s *state) evictHostPane(pane string) {
	seq, kind := s.forgetHostPane(pane), host.ParsePane(pane).Kind
	if byPane, ok := s.agyRaw[kind]; ok {
		s.agyRaw = with(s.agyRaw, kind, withoutKey(byPane, pane))
	}
	if l, ok := s.layouts[kind]; ok {
		l.panes, l.paneIndex = withoutPane(l.panes, pane), withoutKey(l.paneIndex, pane)
		s.layouts = with(s.layouts, kind, l)
	}
	s.layoutSeq = with(s.layoutSeq, kind, seq)
}

// switchHosts drops every observation and layout. The snapshot sequences stay (a refresh already handed out keeps its
// number), and the engine and merge generations advance.
func (s *state) switchHosts() {
	s.epoch++
	s.mergeGen++
	s.hostRows, s.hostAgy, s.agyRaw, s.layouts, s.answerSeq, s.layoutSeq = nil, nil, nil, nil, nil, nil
}

// removeHosts drops the observations, layouts and the answer and layout sequences of kinds. The snapshot sequence and
// the merge generation stay; only the engine generation advances.
func (s *state) removeHosts(kinds []string) {
	s.epoch++
	s.hostRows = without(s.hostRows, func(k string, _ []host.Agent) bool { return slices.Contains(kinds, k) })
	s.hostAgy = without(s.hostAgy, func(k string, _ []AgyRow) bool { return slices.Contains(kinds, k) })
	s.agyRaw = without(s.agyRaw, func(k string, _ map[string]string) bool { return slices.Contains(kinds, k) })
	s.layouts = without(s.layouts, func(k string, _ Layout) bool { return slices.Contains(kinds, k) })
	s.answerSeq = without(s.answerSeq, func(k string, _ uint64) bool { return slices.Contains(kinds, k) })
	s.layoutSeq = without(s.layoutSeq, func(k string, _ uint64) bool { return slices.Contains(kinds, k) })
}

func (s *state) removeBotmux() {
	s.epoch++
	s.hostRows, s.hostAgy = withoutKey(s.hostRows, host.Botmux), withoutKey(s.hostAgy, host.Botmux)
}

func (s *state) nextSnapSeq(kind string) uint64 {
	s.snapSeq = with(s.snapSeq, kind, s.snapSeq[kind]+1)
	return s.snapSeq[kind]
}

// withoutPane drops pane from a host's agent or layout rows without mutating the backing array.
func withoutPane(agents []host.Agent, pane string) []host.Agent {
	return slices.DeleteFunc(slices.Clone(agents), func(a host.Agent) bool { return a.PaneID == pane })
}
