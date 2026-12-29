package panes

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

// A restart, and a clear that fails, make a new row with the id of the one before. What was begun for the old one must
// not promote the new one.
func TestWaitIsToldApartByTheObject(t *testing.T) {
	var b PaneBook
	g := &paneGrantLog{book: &b, held: map[string]string{}}
	old, again := testWait("w", "p", false), testWait("w", "p", false)
	b.AddWait(g, old, "tok")
	if b.RestoreWait(again); b.View().Wait("p") != old {
		t.Fatal("a restore took the place of the row that waits")
	}
	if previous := b.AddWait(g, again, "tok2"); previous != old || b.View().WaitByID("w") != again {
		t.Fatalf("previous row %p, want %p; now %p, want %p", previous, old, b.View().WaitByID("w"), again)
	}
	said := len(g.log)
	if b.Promote(g, old, "a", testBegan) || b.DropWait(g, old) {
		t.Fatal("the row before took a thread, or ended")
	}
	if b.View().Wait("p") != again || b.View().Session("p") != "w" || b.View().Attached("w") != "" || g.held["p"] != "w" || len(g.log) != said {
		t.Fatalf("the row that waits lost its place to the one before: bound to %q, granted to %q, %q", b.View().Session("p"), g.held["p"], g.log[said:])
	}
	if !b.Promote(g, again, "a", testBegan) || b.DropWait(g, again) || b.View().Session("p") != "a" || g.held["p"] != "a" {
		t.Fatalf("the row that waits did not take its thread for good: bound to %q, granted to %q", b.View().Session("p"), g.held["p"])
	}
}

// Ending a pane's binding ends that column alone.
func TestPaneBookUnbindingLeavesTheRestOfTheRow(t *testing.T) {
	for name, unbind := range map[string]func(b *PaneBook, g GrantSweep){
		"forget":                  func(b *PaneBook, g GrantSweep) { b.ReleaseIf(g, "p", b.View().Session("p")) },
		"release":                 func(b *PaneBook, g GrantSweep) { b.ReleaseIf(g, "p", "w") },
		"session taken elsewhere": func(b *PaneBook, g GrantSweep) { b.Bind(g, "p2", "w") },
		"another session's clear": func(b *PaneBook, g GrantSweep) { b.Bind(g, "p", "b"); b.ClearPane(g, "p", "b") },
		"its own clear, then a new": func(b *PaneBook, g GrantSweep) {
			b.ClearPane(g, "p", "w")
			waitManually(b, g, testWait("w2", "p", true))
			b.ReleaseIf(g, "p", b.View().Session("p"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var b PaneBook
			g := &paneGrantLog{book: &b, held: map[string]string{}}
			first := testWait("w0", "p", true)
			waitManually(&b, g, first)
			b.Promote(g, first, "a", testBegan)
			b.AddWait(g, testWait("w", "p", false), "tok")
			b.MarkStarting("p")
			unbind(&b, g)
			if b.View().Session("p") != "" || g.held["p"] != "" {
				t.Fatalf("still bound to %q, granted to %q", b.View().Session("p"), g.held["p"])
			}
			if b.View().Wait("p") == nil || maps.Collect(b.View().Manuals())["p"] != "a" || !b.View().Starting("p") {
				t.Fatalf("waits %v, manual %v, starting %v", b.View().Wait("p"), maps.Collect(b.View().Manuals()), b.View().Starting("p"))
			}
		})
	}
}

// A pane that is gone takes its waiting row along, whoever is bound to it. The scan ends the manual thread, and a start
// its own mark.
func TestEvictionEndsTheRowThatWaits(t *testing.T) {
	for _, bound := range []string{"w", "b", ""} {
		var b PaneBook
		g := &paneGrantLog{book: &b, held: map[string]string{}}
		first, w := testWait("w0", "p", true), testWait("w", "p", false)
		waitManually(&b, g, first)
		b.Promote(g, first, "a", testBegan)
		b.AddWait(g, w, "tok")
		b.MarkStarting("p")
		switch bound {
		case "b":
			b.Bind(g, "p", "b")
			b.BindGrant(g, "tok", "p", "b")
		case "":
			b.ReleaseIf(g, "p", b.View().Session("p"))
		}
		if ended := b.ForgetPane(g, "p"); ended != w || b.View().Wait("p") != nil || b.View().Session("p") != "" || len(g.held) != 0 {
			t.Fatalf("bound to %q: ended %p, want %p; still waits %p, bound to %q, granted %v", bound, ended, w, b.View().Wait("p"), b.View().Session("p"), g.held)
		}
		if maps.Collect(b.View().Manuals())["p"] != "a" || !b.View().Starting("p") {
			t.Fatalf("manual %v, starting %v", maps.Collect(b.View().Manuals()), b.View().Starting("p"))
		}
		if b.ForgetPane(g, "p") != nil || b.DropWait(g, w) || b.Promote(g, w, "c", testBegan) {
			t.Fatal("the row ended twice, or took a thread after its pane was gone")
		}
	}
}

// The three questions whether a thread is free differ, and must: see Promote.
func TestThreadIsFreeForAStartAndForEachKindOfRow(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		held                 func(b *PaneBook, g GrantSweep)
		runsIn               string
		start, own, manually bool
	}{
		{"nobody has it", func(*PaneBook, GrantSweep) {}, "", true, true, true},
		{"it runs in the pane", func(*PaneBook, GrantSweep) {}, "p", true, true, true},
		{"it runs in another pane", func(*PaneBook, GrantSweep) {}, "p9", true, false, false},
		{"another pane is bound to it", func(b *PaneBook, g GrantSweep) { b.Bind(g, "p9", "a") }, "", false, true, true},
		{"another manual pane runs it", func(b *PaneBook, g GrantSweep) {
			w := testWait("w9", "p9", true)
			waitManually(b, g, w)
			b.Promote(g, w, "a", testBegan)
			b.ReleaseIf(g, "p9", "a")
		}, "", true, true, false},
		{"another start claimed it", func(b *PaneBook, _ GrantSweep) { b.Claim("p9", "a") }, "", false, false, false},
		{"the pane's own start claimed it", func(b *PaneBook, _ GrantSweep) { b.Claim("p", "a") }, "", true, true, true},
		{"its claim ended", func(b *PaneBook, _ GrantSweep) { b.Claim("p9", "a"); b.Unclaim("a") }, "", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, manual := range []bool{false, true} {
				var b PaneBook
				g := &paneGrantLog{book: &b, held: map[string]string{}}
				tc.held(&b, g)
				w := testWait("w", "p", manual)
				waitManually(&b, g, w)
				if got := b.Claim("p", "a"); got != tc.start || got && !b.View().Claimed("a") {
					t.Errorf("a start claims it %v (kept %v), want %v", got, b.View().Claimed("a"), tc.start)
				}
				if want := manual && tc.manually || !manual && tc.own; promoteRunning(&b, g, w, "a", tc.runsIn, testBegan) != want {
					t.Errorf("manual %v: took it %v, want %v", manual, !want, want)
				}
			}
		})
	}
}

func TestAttachedRowsAreForgottenAfterAnHour(t *testing.T) {
	var b PaneBook
	g := &paneGrantLog{book: &b, held: map[string]string{}}
	promote := func(id string, at time.Time) {
		w := testWait(id, "p-"+id, false)
		b.AddWait(g, w, "tok")
		b.Promote(g, w, "thread-"+id, at)
	}
	promote("w1", testBegan)
	promote("w2", testBegan.Add(attachedFor)) // not older than an hour yet
	if got := []string{b.View().Attached("w1"), b.View().Attached("w2")}; !slices.Equal(got, []string{"thread-w1", "thread-w2"}) {
		t.Fatalf("attached %q", got)
	}
	promote("w3", testBegan.Add(attachedFor+time.Second))
	if got := []string{b.View().Attached("w1"), b.View().Attached("w2"), b.View().Attached("w3")}; !slices.Equal(got, []string{"", "thread-w2", "thread-w3"}) {
		t.Fatalf("attached %q", got)
	}
}

// Two starts of one pane, whichever ends first: the pane is being opened until both have ended.
func TestAStartEndsOnlyItself(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		var b PaneBook
		starts := []*Start{b.MarkStarting("p"), b.MarkStarting("p")}
		first, last := starts[order[0]], starts[order[1]]
		b.EndStarting(first)
		if b.EndStarting(first); !b.View().Starting("p") || b.View().Starting("p2") {
			t.Fatalf("start %d ended: p opening %v, p2 opening %v", order[0], b.View().Starting("p"), b.View().Starting("p2"))
		}
		if _, starting := b.View().Counts(); starting != 1 {
			t.Fatalf("%d starts under way, want 1", starting)
		}
		if b.EndStarting(last); b.View().Starting("p") || len(b.View().starts) != 0 {
			t.Fatalf("both ended: opening %v, kept %v", b.View().Starting("p"), b.View().starts)
		}
	}
}

// promoteRunning is Promote after a scan saw thread run in runsIn, "" for nowhere.
func promoteRunning(b *PaneBook, g GrantSweep, w *Wait, thread, runsIn string, now time.Time) bool {
	s := b.edit()
	s.agents = map[string]host.Agent{}
	if runsIn != "" {
		s.agents[thread] = host.Agent{PaneID: runsIn}
	}
	return b.Promote(g, w, thread, now)
}

// paneModel is the same state as one map for each column, each operation spelled out against them.
type paneModel struct {
	bound, manual, claims, thread, grants map[string]string
	waits                                 map[string]*Wait
	starting                              map[*Start]string // each start's pane
	at                                    map[string]time.Time
}

func newPaneModel() *paneModel {
	return &paneModel{bound: map[string]string{}, manual: map[string]string{}, claims: map[string]string{}, thread: map[string]string{},
		grants: map[string]string{}, waits: map[string]*Wait{}, starting: map[*Start]string{}, at: map[string]time.Time{}}
}

func (m *paneModel) unbind(pane, session string) {
	if m.bound[pane] == session {
		delete(m.bound, pane)
		delete(m.grants, pane)
	}
}

func (m *paneModel) taken(threads map[string]string, pane, thread string) bool {
	for other, held := range threads {
		if other != pane && held == thread {
			return true
		}
	}
	return false
}

func (m *paneModel) claimed(pane, thread string) bool {
	owner, ok := m.claims[thread]
	return ok && owner != pane
}

func (m *paneModel) mayPromote(w *Wait, thread, runsIn string) bool {
	return m.waits[w.pane] == w && m.bound[w.pane] == w.id && (runsIn == "" || runsIn == w.pane) && !m.claimed(w.pane, thread) &&
		!(w.manual && m.taken(m.manual, w.pane, thread))
}

func (m *paneModel) check(t *rapid.T, op string, b *PaneBook, g *paneGrantLog, rows []*Wait) {
	waits := map[string]*Wait{}
	for _, w := range b.View().Waits() {
		waits[w.pane] = w
	}
	waiting, starting := b.View().Counts()
	if got := maps.Collect(b.View().All()); !maps.Equal(got, m.bound) {
		t.Fatalf("after %s: bound %v, want %v", op, got, m.bound)
	}
	if !maps.Equal(waits, m.waits) || waiting != len(m.waits) {
		t.Fatalf("after %s: %d waiting %v, want %v", op, waiting, waits, m.waits)
	}
	if got := maps.Collect(b.View().Manuals()); !maps.Equal(got, m.manual) {
		t.Fatalf("after %s: manual %v, want %v", op, got, m.manual)
	}
	if !maps.Equal(b.View().claims, m.claims) || starting != len(m.starting) {
		t.Fatalf("after %s: claims %v, want %v; %d starting, want %v", op, b.View().claims, m.claims, starting, m.starting)
	}
	if !maps.Equal(g.held, m.grants) {
		t.Fatalf("after %s: grants %v, want %v", op, g.held, m.grants)
	}
	for pane, session := range g.held {
		if b.View().Session(pane) != session {
			t.Fatalf("after %s: %s is bound to %q but its grant is for %q", op, pane, b.View().Session(pane), session)
		}
	}
	for _, w := range rows {
		if b.View().Attached(w.id) != m.thread[w.id] {
			t.Fatalf("after %s: %s became %q, want %q", op, w.id, b.View().Attached(w.id), m.thread[w.id])
		}
		if now := b.View().WaitByID(w.id); (now == w) != (m.waits[w.pane] == w) {
			t.Fatalf("after %s: %s waits as %p, want %v for %p", op, w.id, now, m.waits[w.pane] == w, w)
		}
	}
	for pane, r := range b.View().rows {
		if r == (paneRow{}) {
			t.Fatalf("after %s: kept an empty row of %s", op, pane)
		}
	}
	for _, pane := range []string{"p1", "p2", "p3"} {
		if want := slices.Contains(slices.Collect(maps.Values(m.starting)), pane); b.View().Starting(pane) != want {
			t.Fatalf("after %s: %s is being opened %v, want %v", op, pane, !want, want)
		}
	}
}

// Whatever the order of the operations, the book has what one map for each column would have, and no pane keeps a grant
// for a session that is not the one bound to it.
func TestPaneBookMatchesOneMapForEachColumn(t *testing.T) {
	ops := []string{"start", "start again", "found", "restart", "restore", "opening", "opened", "claim", "unclaim", "promote", "promote",
		"drop", "bind", "grant", "forget", "evict", "release", "clear", "manual gone", "scan"}
	rapid.Check(t, func(t *rapid.T) {
		b, m, now := &PaneBook{}, newPaneModel(), testBegan
		g := &paneGrantLog{book: b, held: map[string]string{}}
		var rows []*Wait    // every row ever made: a look or a message may still hold one that is gone
		var starts []*Start // every start, ended or not
		row := func(id, pane string, manual bool) *Wait {
			w := testWait(id, pane, manual)
			rows = append(rows, w)
			return w
		}
		fresh := func() string { return fmt.Sprintf("w%d", len(rows)) }
		for range rapid.IntRange(1, 40).Draw(t, "steps") {
			op := rapid.SampledFrom(ops).Draw(t, "op")
			p := rapid.SampledFrom([]string{"p1", "p2", "p3"}).Draw(t, "pane")
			s := rapid.SampledFrom([]string{"a", "b"}).Draw(t, "session")
			var w *Wait
			if len(rows) > 0 {
				w = rapid.SampledFrom(rows).Draw(t, "row")
			}
			switch op {
			case "start", "start again": // again: a clear that failed starts the same row anew
				id := fresh()
				if op == "start again" && w != nil {
					id = w.id
					if rapid.Bool().Draw(t, "same pane") {
						p = w.pane
					}
				}
				next := row(id, p, false)
				token := rapid.SampledFrom([]string{"tok", "", "rejected"}).Draw(t, "token")
				if previous := b.AddWait(g, next, token); previous != m.waits[p] {
					t.Fatalf("the row before was %p, want %p", previous, m.waits[p])
				}
				for other := range maps.Clone(m.bound) {
					if other != p {
						m.unbind(other, id)
					}
				}
				for other, waiting := range maps.Clone(m.waits) {
					if other != p && waiting.id == id {
						delete(m.waits, other)
					}
				}
				m.bound[p], m.waits[p] = id, next
				if token == "tok" {
					m.grants[p] = id
				} else {
					delete(m.grants, p)
				}
			case "found":
				if m.bound[p] == "" {
					next := row(fresh(), p, true)
					waitManually(b, g, next)
					m.bound[p], m.waits[p] = next.id, next
				}
			case "restart": // the bindings come back from the hub, nothing else; grants are the process's
				b.now = nil
				b.RestoreMissing(m.bound)
				next := newPaneModel()
				next.bound, next.grants = m.bound, m.grants
				m = next
			case "restore":
				if w != nil {
					next := row(w.id, w.pane, w.manual)
					b.RestoreWait(next)
					if m.bound[w.pane] == w.id && m.waits[w.pane] == nil {
						m.waits[w.pane] = next
					}
				}
			case "opening":
				start := b.MarkStarting(p)
				if m.starting[start] != "" {
					t.Fatalf("two starts of %s share one mark", p)
				}
				starts, m.starting[start] = append(starts, start), p
			case "opened":
				if len(starts) > 0 {
					start := rapid.SampledFrom(starts).Draw(t, "start")
					b.EndStarting(start)
					delete(m.starting, start)
				}
			case "claim":
				free := !m.taken(m.bound, p, s) && !m.claimed(p, s)
				if b.Claim(p, s) != free {
					t.Fatalf("%s claimed %s: %v, want %v", p, s, !free, free)
				}
				if free {
					m.claims[s] = p
				}
			case "unclaim":
				b.Unclaim(s)
				delete(m.claims, s)
			case "promote":
				if w == nil {
					continue
				}
				runsIn := rapid.SampledFrom([]string{"", "", "p1", "p2", "p3"}).Draw(t, "runs in")
				now = now.Add(time.Duration(rapid.IntRange(0, 45).Draw(t, "minutes")) * time.Minute)
				may, said := m.mayPromote(w, s, runsIn), len(g.log)
				if promoteRunning(b, g, w, s, runsIn, now) != may {
					t.Fatalf("%s (%p) in %s became %s, which runs in %q: %v, want %v", w.id, w, w.pane, s, runsIn, !may, may)
				}
				if !may {
					if len(g.log) != said {
						t.Fatalf("a refused promotion changed the grants: %q", g.log[said:])
					}
					break // check finds the book as it was
				}
				delete(m.waits, w.pane)
				m.bound[w.pane] = s
				if m.grants[w.pane] == w.id {
					m.grants[w.pane] = s
				}
				if w.manual {
					m.manual[w.pane] = s
				}
				for id, at := range m.at {
					if now.Sub(at) > time.Hour {
						delete(m.at, id)
						delete(m.thread, id)
					}
				}
				m.thread[w.id], m.at[w.id] = s, now
			case "drop":
				if w == nil {
					continue
				}
				waits := m.waits[w.pane] == w
				if b.DropWait(g, w) != waits {
					t.Fatalf("%s (%p) in %s ended: %v, want %v", w.id, w, w.pane, !waits, waits)
				}
				if waits {
					delete(m.waits, w.pane)
					m.unbind(w.pane, w.id)
				}
			case "bind":
				if previous := b.Bind(g, p, s); previous != m.bound[p] {
					t.Fatalf("%s was bound to %q, want %q", p, previous, m.bound[p])
				}
				for other := range maps.Clone(m.bound) {
					if other != p {
						m.unbind(other, s)
					}
				}
				if m.bound[p] != s {
					delete(m.grants, p)
				}
				m.bound[p] = s
			case "grant":
				b.BindGrant(g, "tok", p, s)
				if m.bound[p] == s {
					m.grants[p] = s
				}
			case "forget":
				b.ReleaseIf(g, p, b.View().Session(p))
				delete(m.bound, p)
				delete(m.grants, p)
			case "evict":
				if ended := b.ForgetPane(g, p); ended != m.waits[p] {
					t.Fatalf("evicting %s ended %p, want %p", p, ended, m.waits[p])
				}
				delete(m.bound, p)
				delete(m.waits, p)
				delete(m.grants, p)
			case "release":
				b.ReleaseIf(g, p, s)
				m.unbind(p, s)
			case "clear": // of the session bound there, or of one that was
				if w != nil && rapid.Bool().Draw(t, "the row") {
					p, s = w.pane, w.id
				}
				b.ClearPane(g, p, s)
				if m.bound[p] == s {
					delete(m.bound, p)
				}
				if m.waits[p] != nil && m.waits[p].id == s {
					delete(m.waits, p)
				}
				delete(m.grants, p)
			case "manual gone": // as a scan finds that does not list the thread in its pane any more
				if thread := m.manual[p]; thread != "" {
					plan := samePlan(b.View())
					plan.agents[thread] = host.Agent{}
					b.CommitScan(g, plan)
					delete(m.manual, p)
					m.unbind(p, thread)
				}
			case "scan": // the sweep ends the grant unless it is the new session's
				relabelForTest(b, g, p, s)
				m.bound[p] = s
				if m.grants[p] != s {
					delete(m.grants, p)
				}
			}
			m.check(t, op, b, g, rows)
		}
	})
}
