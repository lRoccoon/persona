package panes

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

var testKinds = []string{host.Herdr, host.Orca, host.Tern, host.Rex, host.Botmux}

func agentFor(kind, pane string) host.Agent {
	return host.Agent{Agent: "codex", PaneID: kind + ":" + pane}
}

func layoutWith(panes ...string) Layout {
	rows := make([]host.Agent, 0, len(panes))
	index := map[string]int{}
	for i, p := range panes {
		rows = append(rows, host.Agent{PaneID: p})
		index[p] = i
	}
	return NewLayout(nil, nil, rows, index, time.Time{})
}

func TestAcceptAnswerOldSequenceDoesNotOverwrite(t *testing.T) {
	b := &state{}
	_, seqs := beginRefresh(b, []string{host.Herdr})
	seq := seqs[0]
	if !acceptAnswer(b, host.Herdr, seq, []host.Agent{agentFor(host.Herdr, "p1")}, map[string]string{"p1": "c1"}) {
		t.Fatal("first answer should be written")
	}
	if acceptAnswer(b, host.Herdr, seq-1, []host.Agent{agentFor(host.Herdr, "old")}, nil) {
		t.Fatal("older sequence must not overwrite")
	}
	if got := len(b.hostRows[host.Herdr]); got != 1 {
		t.Fatalf("rows = %d, want 1", got)
	}
	if !acceptAnswer(b, host.Herdr, seq+1, []host.Agent{agentFor(host.Herdr, "p2")}, nil) {
		t.Fatal("newer answer should be written")
	}
	if got := len(b.hostRows[host.Herdr]); got != 1 {
		t.Fatalf("newer answer replaced rows with %d", got)
	}
}

func TestAcceptLayoutZeroSequenceWritesWithoutAdvancing(t *testing.T) {
	b := &state{}
	b.acceptLayout(host.Herdr, 0, layoutWith("p1"))
	if b.layoutSeq[host.Herdr] != 0 {
		t.Fatalf("seq 0 advanced layout sequence to %d", b.layoutSeq[host.Herdr])
	}
	b.acceptLayout(host.Herdr, 0, layoutWith("p2"))
	if len(b.layouts[host.Herdr].panes) != 1 {
		t.Fatal("second seq-0 layout did not replace the first")
	}
	_, seqs := beginRefresh(b, []string{host.Herdr})
	b.acceptLayout(host.Herdr, seqs[0], layoutWith("p3"))
	if b.layoutSeq[host.Herdr] != seqs[0] {
		t.Fatalf("layout seq = %d, want %d", b.layoutSeq[host.Herdr], seqs[0])
	}
	if len(b.layouts[host.Herdr].panes) != 1 {
		t.Fatal("numbered layout did not replace the previous one")
	}
}

// A merge already taken but still running does not fence an older one: only a committed merge does (#17826).
func TestCommitMergeOnlyRejectsBehindCommitted(t *testing.T) {
	b := &state{}
	gen1, _ := b.beginMerge()
	gen2, _ := b.beginMerge()
	if gen1 != 1 || gen2 != 2 {
		t.Fatalf("generations = %d, %d", gen1, gen2)
	}
	if !b.commitMerge(gen1) {
		t.Fatal("merge 1 must commit while merge 2 is still running")
	}
	if !b.commitMerge(gen2) {
		t.Fatal("merge 2 must commit after merge 1")
	}
	if b.commitMerge(gen1) {
		t.Fatal("merge 1 behind the committed merge 2 must be rejected")
	}
	if b.commitMerge(0) == false {
		t.Fatal("gen 0 (no fence) is accepted")
	}
}

func TestEvictPaneFencesOldScanAndClearsObservation(t *testing.T) {
	b := &state{}
	acceptAnswer(b, host.Herdr, 1, []host.Agent{agentFor(host.Herdr, "p1"), agentFor(host.Herdr, "p2")},
		map[string]string{"herdr:p1": "c1", "herdr:p2": "c2"})
	b.acceptLayout(host.Herdr, 1, layoutWith("herdr:p1", "herdr:p2"))
	b.beginMerge()
	seq := evictHostPane(b, "herdr:p1")
	if seq != b.SnapSeq(host.Herdr) {
		t.Fatalf("returned seq %d != snap %d", seq, b.SnapSeq(host.Herdr))
	}
	if b.CommittedGen() != b.MergeGen() || b.CommittedGen() == 0 {
		t.Fatalf("committed %d should advance to merge %d", b.CommittedGen(), b.MergeGen())
	}
	rows := b.hostRows[host.Herdr]
	if len(rows) != 1 || rows[0].PaneID != "herdr:p2" {
		t.Fatalf("host rows not trimmed to the surviving pane: %+v", rows)
	}
	raw := b.agyRaw[host.Herdr]
	if _, ok := raw["herdr:p1"]; ok {
		t.Fatal("evicted pane raw observation remains")
	}
	if raw["herdr:p2"] != "c2" {
		t.Fatalf("other pane raw observation was removed: %v", raw)
	}
	if len(b.layouts[host.Herdr].panes) != 1 || b.layouts[host.Herdr].panes[0].PaneID != "herdr:p2" {
		t.Fatal("layout was not trimmed to the surviving pane")
	}
	if b.layoutSeq[host.Herdr] != seq || b.answerSeq[host.Herdr] != seq {
		t.Fatalf("answer/layout seq = %d/%d, want %d", b.answerSeq[host.Herdr], b.layoutSeq[host.Herdr], seq)
	}
	if b.commitMerge(1) {
		t.Fatal("old merge must be rejected after eviction advanced the committed generation")
	}
}

// A non-herdr shell-only exit removes the agent row and fences the scan but keeps the terminal layout.
func TestForgetPaneKeepsLayout(t *testing.T) {
	b := &state{}
	acceptAnswer(b, host.Orca, 1, []host.Agent{agentFor(host.Orca, "p1")}, nil)
	b.acceptLayout(host.Orca, 1, layoutWith("orca:p1"))
	seq := b.forgetHostPane("orca:p1")
	if len(b.hostRows[host.Orca]) != 0 {
		t.Fatal("agent row removed")
	}
	if len(b.layouts[host.Orca].panes) != 1 {
		t.Fatal("layout pane must stay for a shell-only exit")
	}
	if b.layoutSeq[host.Orca] != 1 {
		t.Fatalf("layout sequence changed to %d", b.layoutSeq[host.Orca])
	}
	if b.answerSeq[host.Orca] != seq {
		t.Fatalf("answer seq = %d want %d", b.answerSeq[host.Orca], seq)
	}
}

func TestSwitchAllHostsKeepsSnapshotSeq(t *testing.T) {
	b := &state{}
	_, _ = beginRefresh(b, []string{host.Herdr, host.Orca})
	acceptAnswer(b, host.Herdr, 1, []host.Agent{agentFor(host.Herdr, "p1")}, map[string]string{"p1": "c"})
	b.acceptLayout(host.Herdr, 1, layoutWith("p1"))
	epoch, mergeGen := b.Epoch(), b.MergeGen()
	committed := b.CommittedGen()
	snap := b.SnapSeq(host.Herdr)
	b.switchHosts()
	if b.Epoch() != epoch+1 {
		t.Fatal("engine epoch must advance")
	}
	if b.MergeGen() != mergeGen+1 {
		t.Fatal("merge generation must advance")
	}
	if b.CommittedGen() != committed {
		t.Fatal("committed generation is not advanced by a switch")
	}
	if b.SnapSeq(host.Herdr) != snap {
		t.Fatal("snapshot sequence must be kept")
	}
	if b.HostAnswered(host.Herdr) || (b.agyRaw[host.Herdr] != nil) || len(b.layouts) != 0 ||
		b.answerSeq[host.Herdr] != 0 || b.layoutSeq[host.Herdr] != 0 {
		t.Fatal("observations and answer/layout sequences must be cleared")
	}
}

func TestRemoveHostsScopedToKinds(t *testing.T) {
	b := &state{}
	_, _ = beginRefresh(b, []string{host.Herdr, host.Orca, host.Tern})
	for _, kind := range []string{host.Herdr, host.Orca, host.Tern} {
		acceptAnswer(b, kind, 1, []host.Agent{agentFor(kind, "p1")}, map[string]string{"p1": "c"})
		b.acceptLayout(kind, 1, layoutWith("p1"))
	}
	epoch, mergeGen := b.Epoch(), b.MergeGen()
	snapHerdr := b.SnapSeq(host.Herdr)
	b.removeHosts([]string{host.Tern})
	if b.Epoch() != epoch+1 {
		t.Fatal("engine epoch must advance")
	}
	if b.MergeGen() != mergeGen {
		t.Fatal("merge generation must not advance on host removal")
	}
	if b.SnapSeq(host.Tern) != 1 || b.SnapSeq(host.Herdr) != snapHerdr {
		t.Fatal("snapshot sequences must stay")
	}
	if b.HostAnswered(host.Tern) || (b.agyRaw[host.Tern] != nil) {
		t.Fatal("removed host observations must go")
	}
	if _, ok := b.LayoutOf(host.Tern); ok {
		t.Fatal("removed host layout must go")
	}
	if b.answerSeq[host.Tern] != 0 || b.layoutSeq[host.Tern] != 0 {
		t.Fatal("removed host answer/layout sequences must go")
	}
	if !b.HostAnswered(host.Herdr) || !b.HostAnswered(host.Orca) || len(b.layouts) != 2 {
		t.Fatal("other hosts must be untouched")
	}
}

func TestRemoveBotmuxOnlyDeletesHostRows(t *testing.T) {
	b := &state{}
	_, _ = beginRefresh(b, []string{host.Botmux, host.Herdr})
	acceptAnswer(b, host.Botmux, 1, []host.Agent{agentFor(host.Botmux, "p1")}, map[string]string{"p1": "c"})
	b.acceptLayout(host.Botmux, 1, layoutWith("botmux:p1"))
	acceptAnswer(b, host.Herdr, 1, []host.Agent{agentFor(host.Herdr, "p9")}, nil)
	epoch := b.Epoch()
	b.removeBotmux()
	if b.Epoch() != epoch+1 {
		t.Fatal("engine epoch must advance")
	}
	if b.HostAnswered(host.Botmux) {
		t.Fatal("botmux host rows must be deleted")
	}
	if !(b.agyRaw[host.Botmux] != nil) || len(b.layouts[host.Botmux].panes) != 1 {
		t.Fatal("botmux raw observation and layout must stay")
	}
	if !b.HostAnswered(host.Herdr) {
		t.Fatal("other hosts must be untouched")
	}
}

// hostModel is the simple rule set the book must match.
type hostModel struct {
	epoch, mergeGen, committed uint64
	snapSeq                    map[string]uint64
	agentsSeq                  map[string]uint64
	layoutSeq                  map[string]uint64
	agents                     map[string]map[string]bool
	raw                        map[string]map[string]string
	layouts                    map[string]map[string]bool
}

func newHostModel() *hostModel {
	return &hostModel{
		snapSeq:   map[string]uint64{},
		agentsSeq: map[string]uint64{},
		layoutSeq: map[string]uint64{},
		agents:    map[string]map[string]bool{},
		raw:       map[string]map[string]string{},
		layouts:   map[string]map[string]bool{},
	}
}

func (m *hostModel) refresh(kinds []string) uint64 {
	for _, k := range kinds {
		m.snapSeq[k]++
	}
	return m.epoch
}

func (m *hostModel) answer(kind string, seq uint64, panes []string, raw map[string]string) {
	if seq < m.agentsSeq[kind] {
		return
	}
	m.agentsSeq[kind] = seq
	if m.agents == nil {
		m.agents = map[string]map[string]bool{}
	}
	rows := map[string]bool{}
	for _, p := range panes {
		rows[p] = true
	}
	m.agents[kind] = rows
	if raw != nil {
		if m.raw == nil {
			m.raw = map[string]map[string]string{}
		}
		m.raw[kind] = maps.Clone(raw)
	}
}

func (m *hostModel) layout(kind string, seq uint64, panes []string) {
	if seq != 0 && seq < m.layoutSeq[kind] {
		return
	}
	if seq > 0 {
		m.layoutSeq[kind] = seq
	}
	if m.layouts == nil {
		m.layouts = map[string]map[string]bool{}
	}
	rows := map[string]bool{}
	for _, p := range panes {
		rows[p] = true
	}
	m.layouts[kind] = rows
}

func (m *hostModel) beginMerge() uint64 {
	m.mergeGen++
	return m.mergeGen
}

func (m *hostModel) commit(gen uint64) bool {
	if gen == 0 {
		return true
	}
	if gen < m.committed {
		return false
	}
	m.committed = gen
	return true
}

func (m *hostModel) forgetPane(pane, kind string) {
	delete(m.agents[kind], pane)
	m.snapSeq[kind]++
	m.agentsSeq[kind] = m.snapSeq[kind]
	m.mergeGen++
	m.committed = m.mergeGen
}

func (m *hostModel) evictPane(pane, kind string) {
	m.forgetPane(pane, kind)
	delete(m.raw[kind], pane)
	delete(m.layouts[kind], pane)
	m.layoutSeq[kind] = m.snapSeq[kind]
}

func (m *hostModel) switchAll() {
	m.epoch++
	m.mergeGen++
	clear(m.agents)
	clear(m.raw)
	clear(m.layouts)
	clear(m.agentsSeq)
	clear(m.layoutSeq)
}

func (m *hostModel) removeHosts(kinds []string) {
	m.epoch++
	for _, k := range kinds {
		delete(m.agents, k)
		delete(m.raw, k)
		delete(m.layouts, k)
		delete(m.layoutSeq, k)
		delete(m.agentsSeq, k)
	}
}

func (m *hostModel) removeBotmux() {
	m.epoch++
	delete(m.agents, host.Botmux)
}

func samePaneSet(got, want map[string]bool) bool {
	if len(got) != len(want) {
		return false
	}
	for p := range want {
		if !got[p] {
			return false
		}
	}
	return true
}

func (m *hostModel) check(t *testing.T, b *state) {
	t.Helper()
	if b.Epoch() != m.epoch || b.MergeGen() != m.mergeGen || b.CommittedGen() != m.committed {
		t.Fatalf("generations: book (%d,%d,%d) model (%d,%d,%d)",
			b.Epoch(), b.MergeGen(), b.CommittedGen(), m.epoch, m.mergeGen, m.committed)
	}
	for _, k := range testKinds {
		if b.SnapSeq(k) != m.snapSeq[k] || b.answerSeq[k] != m.agentsSeq[k] || b.layoutSeq[k] != m.layoutSeq[k] {
			t.Fatalf("seq %s: book (%d,%d,%d) model (%d,%d,%d)", k,
				b.SnapSeq(k), b.answerSeq[k], b.layoutSeq[k], m.snapSeq[k], m.agentsSeq[k], m.layoutSeq[k])
		}
		gotAgents := map[string]bool{}
		for a := range b.HostAgentsOf(k) {
			gotAgents[a.PaneID] = true
		}
		if !samePaneSet(gotAgents, m.agents[k]) {
			t.Fatalf("agents %s: %v want %v", k, gotAgents, m.agents[k])
		}
		gotLayout := map[string]bool{}
		if l, ok := b.LayoutOf(k); ok {
			for p := range l.Panes() {
				gotLayout[p.PaneID] = true
			}
		}
		if !samePaneSet(gotLayout, m.layouts[k]) {
			t.Fatalf("layout %s: %v want %v", k, gotLayout, m.layouts[k])
		}
		_, rawWant := m.raw[k]
		if (b.agyRaw[k] != nil) != rawWant {
			t.Fatalf("raw presence %s: book=%v model=%v", k, (b.agyRaw[k] != nil), rawWant)
		}
	}
	if len(b.layouts) != len(m.layouts) {
		t.Fatalf("layout count %d want %d", len(b.layouts), len(m.layouts))
	}
}

// TestHostBookRapid interleaves refresh, answer, layout, merge commit, eviction and the three invalidations and checks
// the book against the rule model after every step.
func TestHostBookRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := &state{}
		m := newHostModel()
		steps := rapid.IntRange(1, 80).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 9).Draw(rt, "op") {
			case 0:
				kinds := rapid.SliceOf(rapid.SampledFrom(testKinds)).Draw(rt, "kinds")
				kinds = slices.Clone(kinds[:min(len(kinds), 3)])
				if len(kinds) == 0 {
					kinds = []string{testKinds[0]}
				}
				slices.Sort(kinds)
				kinds = slices.Compact(kinds)
				epoch, seqs := beginRefresh(b, kinds)
				if epoch != m.refresh(kinds) {
					t.Fatal("refresh epoch mismatch")
				}
				for i, k := range kinds {
					if seqs[i] != m.snapSeq[k] {
						t.Fatalf("refresh seq for %s", k)
					}
				}
			case 1:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				seq := rapid.Uint64Range(0, m.snapSeq[k]+2).Draw(rt, "seq")
				panes := rapid.SliceOf(rapid.SampledFrom([]string{"p1", "p2", "p3"})).Draw(rt, "panes")
				raw := map[string]string{}
				var rows []host.Agent
				var full []string
				for _, p := range panes {
					fp := k + ":" + p
					full = append(full, fp)
					raw[fp] = "c-" + fp
					rows = append(rows, agentFor(k, p))
				}
				acceptAnswer(b, k, seq, rows, raw)
				m.answer(k, seq, full, raw)
			case 2:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				seq := rapid.Uint64Range(0, m.snapSeq[k]+2).Draw(rt, "seq")
				panes := rapid.SliceOf(rapid.SampledFrom([]string{"p1", "p2", "p3"})).Draw(rt, "panes")
				full := make([]string, 0, len(panes))
				for _, p := range panes {
					full = append(full, k+":"+p)
				}
				b.acceptLayout(k, seq, layoutWith(full...))
				m.layout(k, seq, full)
			case 3:
				gen, _ := b.beginMerge()
				m.beginMerge()
				_ = gen
			case 4:
				gen := rapid.Uint64Range(0, m.mergeGen+1).Draw(rt, "gen")
				got := b.commitMerge(gen)
				want := m.commit(gen)
				if got != want {
					t.Fatalf("commit gen %d: book=%v model=%v", gen, got, want)
				}
			case 5:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				pane := k + ":" + rapid.SampledFrom([]string{"p1", "p2", "p3"}).Draw(rt, "pane")
				b.forgetHostPane(pane)
				m.forgetPane(pane, k)
			case 6:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				pane := k + ":" + rapid.SampledFrom([]string{"p1", "p2", "p3"}).Draw(rt, "pane")
				evictHostPane(b, pane)
				m.evictPane(pane, k)
			case 7:
				b.switchHosts()
				m.switchAll()
			case 8:
				kinds := rapid.SliceOf(rapid.SampledFrom(testKinds)).Draw(rt, "kinds")
				kinds = slices.Clone(kinds[:min(len(kinds), 3)])
				if len(kinds) == 0 {
					kinds = []string{testKinds[0]}
				}
				slices.Sort(kinds)
				kinds = slices.Compact(kinds)
				b.removeHosts(kinds)
				m.removeHosts(kinds)
			case 9:
				b.removeBotmux()
				m.removeBotmux()
			}
			m.check(t, b)
		}
	})
}

// An eviction ends the binding, the grant, the row that waits there and what the host said, in one call: nothing taken
// before it brings the pane back.
func TestEvictPaneEndsAllThereIsOfIt(t *testing.T) {
	const pane = "orca:p1"
	for name, evict := range map[string]func(b *PaneBook, g GrantSweep) *Wait{
		"the pane is gone":        func(b *PaneBook, g GrantSweep) *Wait { return b.EvictPane(g, pane) },
		"only its shell is there": func(b *PaneBook, g GrantSweep) *Wait { return b.EvictAgent(g, pane) },
	} {
		var b PaneBook
		grants := &recordingGrants{}
		epoch, seqs := b.BeginRefresh(host.Orca)
		gen, union, err := b.AcceptAnswers(epoch, []HostAnswer{NewHostAnswer(host.Orca, seqs[0], []host.Agent{agentFor(host.Orca, "p1")}, nil, nil)}, true)
		if err != nil || b.AcceptLayout(epoch, host.Orca, seqs[0], layoutWith(pane)) != nil {
			t.Fatal("the answer was refused")
		}
		wait := NewWait("wait-1", pane, "/tmp", time.Now(), false, "")
		b.AddWait(grants, wait, "tok")
		late := NewScanPlan(b.View(), epoch, gen, map[string]host.Agent{"wait-1": union[0]}, nil, AgyScan{})
		b.CommitScan(grants, late)
		if ended := evict(&b, grants); ended != wait {
			t.Fatalf("%s: ended %v, want the waiting row", name, ended)
		}
		if outcome := b.CommitScan(grants, late); outcome != ScanBehind {
			t.Errorf("%s: a scan from before ended as %v", name, outcome)
		}
		_, _, _ = b.AcceptAnswers(epoch, []HostAnswer{NewHostAnswer(host.Orca, seqs[0], union, nil, nil)}, false)
		_, live := b.View().AgentOK("wait-1")
		if live || b.View().Session(pane) != "" || b.Promote(grants, wait, "thread-1", time.Now()) || !slices.Equal(grants.revoked, []string{pane}) {
			t.Errorf("%s: live %v, bound to %q, revoked %v", name, live, b.View().Session(pane), grants.revoked)
		}
		if left := len(slices.Collect(b.View().HostAgentsOf(host.Orca))); left != 0 {
			t.Errorf("%s: its host still lists %d", name, left)
		}
		if l, _ := b.View().LayoutOf(host.Orca); (l.PaneCount() == 0) != (name == "the pane is gone") {
			t.Errorf("%s: %d panes in the layout", name, l.PaneCount())
		}
	}
}

func beginRefresh(b *state, kinds []string) (epoch uint64, seqs []uint64) {
	for _, kind := range kinds {
		seqs = append(seqs, b.nextSnapSeq(kind))
	}
	return b.epoch, seqs
}

func acceptAnswer(b *state, kind string, seq uint64, agents []host.Agent, agyRaw map[string]string) bool {
	written := seq >= b.answerSeq[kind]
	b.acceptAnswer(NewHostAnswer(kind, seq, agents, nil, agyRaw))
	return written
}

func evictHostPane(b *state, pane string) (seq uint64) {
	b.evictHostPane(pane)
	return b.snapSeq[host.ParsePane(pane).Kind]
}

type recordingGrants struct {
	bindings []string
	rebinds  []string
	revoked  []string
}

func (g *recordingGrants) Bind(token, pane, session string, waiting bool) bool {
	g.bindings = append(g.bindings, pane)
	return true
}
func (g *recordingGrants) RebindPane(pane, oldSession, newSession string) {
	g.rebinds = append(g.rebinds, pane)
}
func (g *recordingGrants) RevokePane(pane string) { g.revoked = append(g.revoked, pane) }
func (g *recordingGrants) Sweep(View)             {}
func (g *recordingGrants) Save()                  {}
