package readonlyreport

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

// Whatever crosses in time, a grant is never good for a session that is not the one bound to its pane, and never ends
// while its session stays there. Each worker owns one pane and one session and is alone in moving them: what it did last
// is what the book and the registry have to say, whatever scans, evictions of other panes, switches and checks of the
// others come between. With two locks taken in both orders the test does not end.
func TestRapidGrantsFollowTheBindings(t *testing.T) {
	tmp := t.TempDir
	ops := []string{"bind", "grant", "move away", "wait and promote", "release", "evict", "check", "check"}
	rapid.Check(t, func(t *rapid.T) {
		dir := tmp()
		var book panes.PaneBook
		var grants Holder
		grants.Set(OpenShared(filepath.Join(dir, "grants.json"), nil))
		registry := host.NewRegistry(hostStub{kind: host.Herdr}, hostStub{kind: host.Orca})
		sweeping := func() Sweeping { return NewSweeping(nil, CodexSessions{}, false, nil, registry) }
		plans := make([][]string, 3)
		for i := range plans {
			plans[i] = rapid.SliceOfN(rapid.SampledFrom(ops), 1, 8).Draw(t, fmt.Sprintf("worker %d", i))
		}
		scans := rapid.SliceOfN(rapid.SampledFrom([]string{"scan", "scan", "switch", "remove orca", "sweep"}), 1, 10).Draw(t, "scans")

		var mu sync.Mutex // what each worker runs where, for the scans to find
		live := map[string]host.Agent{}
		run := func(session, pane string) {
			mu.Lock()
			defer mu.Unlock()
			delete(live, session)
			if pane != "" {
				live[session] = codexAgent(pane, session)
			}
		}
		var failed, tokens sync.Map
		var workers, scanner, asker sync.WaitGroup
		done := make(chan struct{})
		asker.Go(func() { // the helpers of all of them, which ask whatever is moved meanwhile
			for {
				select {
				case <-done:
					return
				default:
				}
				tokens.Range(func(token, _ any) bool {
					book.CheckGrant(NewPaneCheck(grants.Get(), token.(string), "mcp.call", sweeping()))
					return true
				})
				runtime.Gosched()
			}
		})
		for i, plan := range plans {
			workers.Go(func() {
				session, other := fmt.Sprintf("0000000%d-0000-4000-8000-000000000001", i), fmt.Sprintf("0000000%d-0000-4000-8000-000000000002", i)
				pane, away := fmt.Sprintf("w%d:p1", i), fmt.Sprintf("w%d:p2", i)
				// A start holds the pane: its session counts as live there whichever scan misses it.
				defer book.EndStarting(book.MarkStarting(pane))
				token := ""
				give := func(waiting bool) {
					token, _ = grants.Make().Issue(peerBinary)
					tokens.Store(token, true)
					if !waiting {
						book.BindGrant(NewPaneGrants(&grants), token, pane, session)
					}
				}
				for step, op := range plan {
					ends := false
					switch op {
					case "bind":
						book.Bind(NewPaneGrants(&grants), pane, session) // again: an unchanged binding keeps its grant
						run(session, pane)
					case "grant":
						book.Bind(NewPaneGrants(&grants), pane, session)
						run(session, pane)
						give(false)
					case "move away":
						run(session, "")
						book.Bind(NewPaneGrants(&grants), pane, other)
						book.Bind(NewPaneGrants(&grants), away, session)
						ends = true
					case "wait and promote":
						w := panes.NewWait(fmt.Sprintf("codex-%s%d%02d", "c0de0000-0000-4000-8000-0000000000", i, step), pane, "/", time.Now(), false, "")
						run(session, "")
						give(true)
						book.AddWait(NewPaneGrants(&grants), w, token)
						if !book.Promote(NewPaneGrants(&grants), w, session, time.Now()) {
							failed.Store("promotion", fmt.Sprintf("%s did not get %s", pane, session))
						}
						run(session, pane)
					case "release":
						book.ReleaseIf(NewPaneGrants(&grants), pane, session)
						ends = true
					case "evict":
						run(session, "")
						book.EvictPane(NewPaneGrants(&grants), pane)
						ends = true
					}
					if ends && token != "" && grants.Get().Has(token) {
						failed.Store("kept", fmt.Sprintf("%s of %s: the grant outlived the binding", op, pane))
					}
					if ends {
						token = ""
					}
					if token == "" {
						continue
					}
					check := NewPaneCheck(grants.Get(), token, "mcp.call", sweeping())
					book.CheckGrant(check)
					if view, status, _ := check.Answer(); status != StatusLive || view.Session() != session || view.Pane() != pane {
						failed.Store("lost", fmt.Sprintf("after %s: the grant of %s in %s is %s for %q", op, session, pane, status, view.Session()))
					}
				}
			})
		}
		scanner.Go(func() {
			for _, op := range scans {
				switch op {
				case "scan":
					epoch, seqs := book.BeginRefresh(host.Herdr)
					mu.Lock()
					var found []host.Agent
					for _, a := range live {
						found = append(found, a)
					}
					mu.Unlock()
					gen, union, err := book.AcceptAnswers(epoch, []panes.HostAnswer{panes.NewHostAnswer(host.Herdr, seqs[0], found, nil, nil)}, false)
					if err != nil {
						continue
					}
					for outcome := panes.ScanStale; outcome == panes.ScanStale; {
						v, rows := book.View(), map[string]host.Agent{}
						for _, a := range union {
							if v.Session(a.PaneID) == a.SessionID() { // what a scan lists follows the bindings
								rows[a.SessionID()] = a
							}
						}
						outcome = book.CommitScan(NewSweepingGrants(&grants, sweeping()), panes.NewScanPlan(v, epoch, gen, rows, nil, panes.AgyScan{}))
					}
				case "switch":
					book.SwitchHosts(NewSweepingGrants(&grants, sweeping()))
				case "remove orca":
					book.RemoveHosts(NewSweepingGrants(&grants, sweeping()), []string{host.Orca})
				case "sweep":
					book.SweepGrants(NewSweepingGrants(&grants, sweeping()))
				}
			}
		})
		workers.Wait()
		scanner.Wait()
		close(done)
		asker.Wait()
		failed.Range(func(_, why any) bool { t.Fatal(why); return false })
		// What is on disk is what the registry has: no write of an older table came last.
		want := []string{}
		reg := grants.Get()
		reg.mu.Lock()
		for token, g := range reg.grants {
			if g.ready == nil {
				want = append(want, token)
			}
		}
		reg.mu.Unlock()
		reopened, got := OpenShared(filepath.Join(dir, "grants.json"), nil), []string{}
		for token := range reopened.grants {
			got = append(got, token)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%d grants on disk, %d in memory", len(got), len(want))
		}
	})
}

// A connection that is over ends none of the shared grants, although its scan began while it was served.
func TestAScanOfAnEndedConnectionEndsNoGrant(t *testing.T) {
	for name, over := range map[string]bool{"served": false, "ended": true} {
		var old, next panes.PaneBook
		var grants Holder
		token, err := grants.Make().Issue(peerBinary)
		if err != nil {
			t.Fatal(err)
		}
		next.Bind(NewPaneGrants(&grants), testPane, testSess1)
		next.BindGrant(NewPaneGrants(&grants), token, testPane, testSess1)
		life, end := context.WithCancel(t.Context())
		sweep := NewSweepingGrants(&grants, NewSweeping(life, CodexSessions{}, false, nil, host.NewRegistry()))
		if over {
			end()
		}
		plan := panes.NewScanPlan(old.View(), 0, 0, map[string]host.Agent{testSess2: codexAgent(secondPane, testSess2)}, nil, panes.AgyScan{})
		if outcome := old.CommitScan(sweep, plan); outcome != panes.ScanCommitted || grants.Get().Has(token) != over {
			t.Errorf("%s: %v, grant kept %v, want %v", name, outcome, grants.Get().Has(token), over)
		}
		sweep.RevokePane(testPane)
		if grants.Get().Has(token) != over {
			t.Errorf("%s: after a revocation by the scan the grant is kept %v, want %v", name, grants.Get().Has(token), over)
		}
		end()
	}
}
