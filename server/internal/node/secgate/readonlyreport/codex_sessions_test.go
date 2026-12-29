package readonlyreport

import (
	"maps"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

const (
	publicID   = "c0de-10000000000000000000000000000001"
	secondPane = "orca:t1:l1"
)

// liveBefore is SessionLive, and resolveBefore ResolveCodexSession, as they were when a sweep resolved each row as it
// came to it. They are the reference for a sweep that reads rows resolved beforehand.
func liveBefore(session, pane string, p Presence, resolve func(string, host.Agent) string) bool {
	if session == "" || pane == "" || p.bound(pane) != session {
		return false
	}
	if w := p.waitingFn(pane); w != "" {
		return w == session
	}
	matched := false
	for id, a := range p.agents {
		if a.PaneID != pane || a.Agent != "codex" || codexask.IsWaitID(id) {
			continue
		}
		sid := resolve(id, a)
		if sid == "" {
			continue
		}
		if sid != session {
			return false
		}
		matched = true
	}
	if codexask.IsWaitID(session) {
		return false
	}
	if a, ok := p.agents[session]; ok {
		return a.PaneID == pane
	}
	return matched || p.starting(pane)
}

func resolveBefore(id string, a host.Agent, known func(public, reported string) bool, publicFor func(pane, reported string) string) string {
	if codexask.IsWaitID(id) {
		return ""
	}
	reported := a.SessionID()
	if reported == "" {
		if nodeclient.ValidSessionID(id) {
			return id
		}
		return ""
	}
	if reported == id || known(id, reported) {
		return id
	}
	if pub := publicFor(a.PaneID, reported); pub != "" {
		return pub
	}
	return reported
}

// A sweep ends the grants it ended when it resolved each row itself. A row that changed since it was resolved can only
// keep a grant, and only one that some answer for that row would keep.
func TestRapidSweepOfResolvedRows(t *testing.T) {
	ids := rapid.SampledFrom([]string{testSess1, testSess2, publicID, waitIDVal, "codex-w1-p2"})
	panes := rapid.SampledFrom([]string{testPane, secondPane})
	threads := rapid.SampledFrom([]string{"", testSess1, testSess2, otherUUID})
	row := rapid.Custom(func(t *rapid.T) host.Agent {
		a := codexAgent(panes.Draw(t, "pane"), threads.Draw(t, "reported"))
		if rapid.IntRange(0, 9).Draw(t, "agent") == 9 {
			a.Agent = "claude"
		}
		return a
	})
	rapid.Check(t, func(t *rapid.T) {
		// The Codex registry: the thread each public ID is of, and the public ID of a thread in a pane.
		threadOf := rapid.MapOf(ids, threads).Draw(t, "registered")
		publicOf := rapid.MapOf(threads, rapid.SampledFrom([]string{"", testSess1, publicID})).Draw(t, "public")
		known := func(public, reported string) bool { return threadOf[public] == reported }
		publicFor := func(_, reported string) string { return publicOf[reported] }

		rows := rapid.MapOfN(ids, row, 0, 3).Draw(t, "rows")
		after := maps.Clone(rows)
		for range rapid.IntRange(0, 2).Draw(t, "changes") {
			id := ids.Draw(t, "changed")
			if rapid.Bool().Draw(t, "gone") {
				delete(after, id)
			} else {
				after[id] = row.Draw(t, "row")
			}
		}

		reg := New()
		type bound struct {
			pane, session string
			grace         bool
		}
		grants, bindings := map[string]bound{}, map[string]string{}
		for _, pane := range []string{testPane, secondPane} {
			g := bound{pane, ids.Draw(t, "session"), rapid.IntRange(0, 4).Draw(t, "grace") == 4}
			token, err := reg.Issue(peerBinary)
			if err != nil {
				t.Fatal(err)
			}
			grace := time.Duration(0)
			if g.grace {
				grace = time.Hour
			}
			reg.BindWithGrace(token, pane, g.session, false, grace)
			grants[token], bindings[pane] = g, g.session
			if rapid.IntRange(0, 5).Draw(t, "bound to another") == 5 {
				bindings[pane] = ids.Draw(t, "binding")
			}
		}
		maps.DeleteFunc(grants, func(token string, _ bound) bool { return !reg.Has(token) }) // one session, one grant

		waits := map[string]string{}
		if rapid.IntRange(0, 4).Draw(t, "waits") == 4 {
			waits[panes.Draw(t, "waiting pane")] = waitIDVal
		}
		starting := rapid.MapOf(panes, rapid.Bool()).Draw(t, "starting")
		answered := rapid.MapOf(panes, rapid.Just(true)).Draw(t, "answered")

		sweeping := false
		resolved := reg.ResolveCodex(rows, func(id string, a host.Agent) string {
			if sweeping || !reg.mu.TryLock() {
				t.Fatal("a row was resolved in the sweep, or under the registry's lock")
			}
			reg.mu.Unlock()
			return ResolveCodexSession(id, a, known, publicFor)
		})
		sweeping = true
		presence := BuildPresenceWithWaiting(func(pane string) string { return bindings[pane] }, after,
			func(pane string) bool { return starting[pane] }, func(pane string) string { return waits[pane] }, true).
			WithHostReadiness(func(pane string) bool { return answered[pane] })
		reg.Prune(presence.WithCodexSessions(resolved), nil)

		for token, g := range grants {
			ref := presence
			ref.starting = func(pane string) bool { return starting[pane] || g.grace }
			resolve := func(id string, a host.Agent) string { return resolveBefore(id, a, known, publicFor) }
			live := liveBefore(g.session, g.pane, ref, resolve)
			// The best a changed row could say of the grant is that it runs its session.
			atBest := liveBefore(g.session, g.pane, ref, func(id string, a host.Agent) string {
				old, same := rows[id]
				same = same && old.Agent == a.Agent && old.PaneID == a.PaneID && old.SessionID() == a.SessionID()
				if reported := a.SessionID(); reported == "" || reported == id || same {
					return resolve(id, a)
				}
				return g.session
			})
			kept := reg.Has(token)
			if live && !kept {
				t.Fatalf("the sweep ended the grant of %s in %s, which is live", g.session, g.pane)
			}
			if want := atBest || !answered[g.pane]; kept != want {
				t.Fatalf("grant of %s in %s kept: %v, want %v", g.session, g.pane, kept, want)
			}
		}
	})
}

// What each kind of row does to the grant of a session in its pane.
func TestSweepOfAnUnresolvedRow(t *testing.T) {
	changed := codexAgent(testPane, otherUUID)
	for name, tc := range map[string]struct {
		resolved, rows map[string]host.Agent
		kept           bool
	}{
		"its host names the row's own thread": {
			resolved: map[string]host.Agent{publicID: changed}, rows: map[string]host.Agent{publicID: changed}, kept: true},
		"the row is new": {rows: map[string]host.Agent{publicID: changed}, kept: true},
		"the row names another thread now": {
			resolved: map[string]host.Agent{publicID: codexAgent(testPane, testSess2)}, rows: map[string]host.Agent{publicID: changed}, kept: true},
		"another session is in the pane too": {
			rows: map[string]host.Agent{publicID: changed, testSess1: codexAgent(testPane, testSess1)}},
		"the session runs in another pane": {
			rows: map[string]host.Agent{testSess2: changed, publicID: codexAgent(secondPane, publicID)}},
		"no row is left": {resolved: map[string]host.Agent{publicID: changed}},
	} {
		t.Run(name, func(t *testing.T) {
			reg := New()
			token, err := reg.Issue(peerBinary)
			if err != nil {
				t.Fatal(err)
			}
			reg.Bind(token, testPane, publicID, false)
			resolved := reg.ResolveCodex(tc.resolved, func(id string, a host.Agent) string {
				return ResolveCodexSession(id, a, func(public, reported string) bool { return public == publicID && reported == otherUUID },
					func(_, reported string) string { return reported })
			})
			reg.Prune(readyPresence(map[string]string{testPane: publicID}, tc.rows).WithCodexSessions(resolved), nil)
			if reg.Has(token) != tc.kept {
				t.Fatalf("grant kept: %v, want %v", reg.Has(token), tc.kept)
			}
		})
	}
	if _, resolved := (*Registry)(nil).ResolveCodex(map[string]host.Agent{publicID: changed}, nil).session(publicID, changed); resolved {
		t.Fatal("a node that never made a grant resolved a row")
	}
}

// A check that meets a row it was not given the session of ends nothing and says so; with the row resolved it decides.
func TestCheckOfAnUnresolvedRow(t *testing.T) {
	row := codexAgent(testPane, otherUUID)
	for name, tc := range map[string]struct{ runs, status string }{
		"it runs the session":     {publicID, StatusLive},
		"it runs another session": {testSess1, StatusDead},
	} {
		reg := New()
		token, err := reg.Issue(peerBinary)
		if err != nil {
			t.Fatal(err)
		}
		reg.Bind(token, testPane, publicID, false)
		rows := map[string]host.Agent{publicID: row}
		resolve := func(string, host.Agent) string { return tc.runs }
		presence := readyPresence(map[string]string{testPane: publicID}, rows)
		before := reg.ResolveCodex(map[string]host.Agent{publicID: codexAgent(testPane, testSess2)}, resolve)
		if _, status, refusal := reg.Access(token, presence.WithCodexSessions(before), "mcp.call"); status != StatusUnresolved || refusal != "" || !reg.Has(token) {
			t.Fatalf("%s: a check with an older row: %s %q, kept %v", name, status, refusal, reg.Has(token))
		}
		if _, status, _ := reg.Access(token, presence.WithCodexSessions(reg.ResolveCodex(rows, resolve)), "mcp.call"); status != tc.status {
			t.Fatalf("%s: resolved as %s, want %s", name, status, tc.status)
		}
	}
}
