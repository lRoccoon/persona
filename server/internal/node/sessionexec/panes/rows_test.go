package panes

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type rowGrants struct {
	revoked []string
	rebound []string
}

func (g *rowGrants) Bind(string, string, string, bool) bool { return true }
func (g *rowGrants) RebindPane(pane, oldSession, newSession string) {
	g.rebound = append(g.rebound, pane)
}
func (g *rowGrants) Sweep(View)             {}
func (g *rowGrants) Save()                  {}
func (g *rowGrants) RevokePane(pane string) { g.revoked = append(g.revoked, pane) }

func agentRow(pane, id string) host.Agent {
	return host.Agent{Agent: "codex", PaneID: pane, AgentSession: &host.AgentSession{Kind: "id", Value: id}}
}

// A scan binding rename keeps the grant: the sweep, not the rename, ends it.
func TestCommitScanRenameDoesNotRevokeGrant(t *testing.T) {
	var b PaneBook
	g := &rowGrants{}
	b.Bind(g, "p1", "old")
	g.revoked = nil
	b.CommitScan(g, ScanPlan{
		agents:   map[string]host.Agent{"new": agentRow("p1", "new")},
		onList:   map[string]bool{},
		relabels: []relabel{{pane: "p1", newID: "new"}},
		judged:   b.View().judged,
	})
	if b.View().Session("p1") != "new" {
		t.Fatal("binding was not renamed")
	}
	if len(g.revoked) != 0 {
		t.Fatalf("rename revoked grants: %v", g.revoked)
	}
	if len(g.rebound) != 0 {
		t.Fatalf("rename rebound grants: %v", g.rebound)
	}
}

// The agents-list table is replaced whole; a map a list build captured stays untouched.
func TestCommitScanReplacesListTableWithoutMutatingOldMap(t *testing.T) {
	held := map[string]bool{"old": true}
	b := SeededForTest(nil, nil, held)
	b.CommitScan(&rowGrants{}, ScanPlan{
		agents: map[string]host.Agent{"new": agentRow("p1", "new")},
		onList: map[string]bool{"new": true},
	})
	if held["new"] || !held["old"] {
		t.Fatalf("the map held by a building list was mutated: %v", held)
	}
	if !b.View().OnAgentsList("new") || b.View().OnAgentsList("old") {
		t.Fatal("the committed list markers were not replaced")
	}
}

// Promotion moves the active row and its list marker from the waiting id to the thread in the same call.
func TestPromoteMovesActiveRow(t *testing.T) {
	var b PaneBook
	g := &rowGrants{}
	w := NewWait("wait-1", "p1", "/tmp", time.Now(), false, "")
	b.CommitScan(g, NewScanPlan(b.View(), 0, 0, map[string]host.Agent{"wait-1": agentRow("p1", "wait-1")}, map[string]bool{"wait-1": true}, AgyScan{}).WithManualWait(w))

	if !b.Promote(g, w, "thread-1", time.Now()) {
		t.Fatal("promotion refused")
	}
	if _, ok := b.View().AgentOK("wait-1"); ok {
		t.Fatal("waiting id row remains after promotion")
	}
	row, ok := b.View().AgentOK("thread-1")
	if !ok || row.PaneID != "p1" {
		t.Fatalf("thread row missing: %+v ok=%v", row, ok)
	}
	if !b.View().OnAgentsList("thread-1") || b.View().OnAgentsList("wait-1") {
		t.Fatal("list marker did not move with the row")
	}
}

// Eviction drops the active row and alias for the gone pane while the other pane's row stays.
func TestForgetRowsScopedToPane(t *testing.T) {
	b := &state{}
	b.agents = map[string]host.Agent{
		"a": agentRow("p1", "a"),
		"c": agentRow("p2", "c"),
	}
	b.aliases = map[string]Alias{"fallback": {id: "a", pane: "p1"}, "keep": {id: "c", pane: "p2"}}
	b.onList = map[string]bool{"a": true, "c": true}

	b.forgetRows("p1")

	if _, ok := b.AgentOK("a"); ok {
		t.Fatal("evicted pane row remains")
	}
	if _, ok := b.AgentOK("c"); !ok {
		t.Fatal("other pane row removed")
	}
	if _, ok := b.Alias("fallback"); ok {
		t.Fatal("evicted pane alias remains")
	}
	if _, ok := b.Alias("keep"); !ok {
		t.Fatal("other pane alias removed")
	}
}

// A scan judged before a hook, a start or a promotion changed who runs where commits nothing: it is judged again.
func TestCommitScanRefusesWhatChangedSinceItWasJudged(t *testing.T) {
	g := &rowGrants{}
	for name, change := range map[string]func(b *PaneBook, w *Wait){
		"a hook":      func(b *PaneBook, _ *Wait) { b.Bind(g, "p1", "hooked") },
		"a start":     func(b *PaneBook, _ *Wait) { b.MarkStarting("p1") },
		"a promotion": func(b *PaneBook, w *Wait) { b.Promote(g, w, "thread", time.Now()) },
		"an eviction": func(b *PaneBook, _ *Wait) { b.EvictPane(g, "p2") },
		"a release":   func(b *PaneBook, _ *Wait) { b.ReleaseIf(g, "p1", "a") },
	} {
		b := SeededForTest(map[string]string{"p1": "a"}, nil, nil)
		w := NewWait("wait", "p2", "/", time.Now(), false, "")
		b.AddWait(g, w, "")
		judge := func() ScanPlan {
			return NewScanPlan(b.View(), 0, 0, map[string]host.Agent{"a2": agentRow("p1", "a2")}, nil, AgyScan{}).WithRelabel("p1", "a2")
		}
		plan := judge()
		change(&b, w)
		bound := b.View().Session("p1")
		if got := b.CommitScan(g, plan); got != ScanStale || b.View().Session("p1") != bound || b.View().AgentCount() != 0 {
			t.Errorf("%s: ended as %v, p1 bound to %q, want %q", name, got, b.View().Session("p1"), bound)
		}
		if got := b.CommitScan(g, judge()); got != ScanCommitted || b.View().Session("p1") != "a2" {
			t.Errorf("%s: judged again it ended as %v", name, got)
		}
	}
}

// Answers of a refresh begun before the hosts were switched, or some removed, are the old engine's.
func TestAnswersFromBeforeASwitchAreRefused(t *testing.T) {
	g := &rowGrants{}
	for name, change := range map[string]func(b *PaneBook){
		"switch": func(b *PaneBook) { b.SwitchHosts(g) },
		"remove": func(b *PaneBook) { b.RemoveHosts(g, []string{host.Orca}) },
		"botmux": func(b *PaneBook) { b.RemoveBotmux(g) },
	} {
		var b PaneBook
		epoch, seqs := b.BeginRefresh(host.Orca)
		plan := NewScanPlan(b.View(), epoch, 0, map[string]host.Agent{"a": agentRow("orca:p", "a")}, nil, AgyScan{})
		change(&b)
		_, _, err := b.AcceptAnswers(epoch, []HostAnswer{NewHostAnswer(host.Orca, seqs[0], []host.Agent{agentRow("orca:p", "a")}, nil, nil)}, false)
		if err != ErrEngineChanged || b.AcceptLayout(epoch, host.Orca, seqs[0], Layout{}) != ErrEngineChanged || b.CommitScan(g, plan) != ScanEngineChanged || b.View().AnyHostAnswered() {
			t.Errorf("%s: the old answer was taken (%v)", name, err)
		}
	}
}
