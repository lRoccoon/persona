//go:build !node_shard || node_host

package node

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

// Pure Subscriptions / Watch urgency and NextChange white-box tests moved to
// agentexec/termhost/herdr/classic/hostherdr_watch_test.go and
// agentexec/termhost/herdr/signals_test.go. This file keeps Node-bound
// resubscribe, hostDue, backoff and refresh tests.

func TestPanesChangedResubscribes(t *testing.T) {
	n := &Node{panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {PaneID: "w1:p1"}}, nil), events: newHerdrEvents()}
	cancelled := 0
	n.events.SetSubscription("w1:p1", func() { cancelled++ })
	n.panesChanged()
	if cancelled != 0 {
		t.Fatal("same panes must keep the subscription")
	}
	seedLiveAgent(n, "s2", host.Agent{PaneID: "w2:p1"})
	n.panesChanged()
	if cancelled != 1 || !n.events.Resubbed() || n.events.Panes() != "w1:p1 w2:p1" {
		t.Fatalf("cancelled %d resubbed %v panes %q", cancelled, n.events.Resubbed(), n.events.Panes())
	}
}

func TestHostDue(t *testing.T) {
	herdrSig, coreSig := newWatcherSignals(), newWatcherSignals()
	n := &Node{
		panes:   panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		hostSig: map[string]*watcherSignals{host.Herdr: herdrSig, host.HerdrCore: coreSig},
	}
	now := time.Now()
	// Without a live stream an inventory host is polled every tick.
	if !n.hostDue(host.Herdr, now, false) {
		t.Fatal("without an event stream herdr is polled every tick")
	}
	herdrSig.SetLive(herdrSig.WatcherID())
	coreSig.SetLive(coreSig.WatcherID())
	if n.hostDue(host.Herdr, now, false) {
		t.Fatal("with events, a fresh snapshot is enough")
	}
	if !n.hostDue(host.Herdr, now.Add(-slowSnapshot), false) {
		t.Fatal("the slow snapshot still runs")
	}
	if !n.hostDue(host.HerdrCore, now, true) || n.hostDue(host.Herdr, now, false) {
		t.Fatal("only the kicked host is due")
	}
	// a compatible CLI state lives in the title spinner, which sends no event: its own host stays due, the other one not.
	seedLiveAgent(n, "t1", host.Agent{Agent: traexAgent, PaneID: "herdr-core:t9"})
	if n.hostDue(host.Herdr, now, false) {
		t.Fatal("TRAE CLI in herdr-core must not make herdr poll")
	}
	if !n.hostDue(host.HerdrCore, now, false) {
		t.Fatal("TRAE CLI in herdr-core keeps it polling")
	}
}

func TestHostsWithoutWatchers(t *testing.T) {
	n := &Node{hosts: host.NewRegistry(newTmuxHost())}
	now := time.Now()
	if !n.hostDue(host.Orca, now, false) || n.hostDue(host.Tmux, now, false) {
		t.Fatal("poll inventory hosts only")
	}
	if !n.hostDue(host.Tmux, time.Time{}, false) || !n.hostDue(host.Tmux, now, true) {
		t.Fatal("passive host lost its initial or requested refresh")
	}
}

func TestHostFailBackoff(t *testing.T) {
	b := newHostFailBackoff()
	t0 := time.Date(2026, 11, 21, 16, 0, 0, 0, time.UTC)

	if b.skip(host.Herdr, t0, false) {
		t.Fatal("fresh host must not be skipped")
	}
	wantGaps := []time.Duration{
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	now := t0
	for i, want := range wantGaps {
		b.record(host.Herdr, true, now)
		if !b.skip(host.Herdr, now.Add(want-time.Millisecond), false) {
			t.Fatalf("step %d: expected skip before %s", i, want)
		}
		if b.skip(host.HerdrCore, now.Add(time.Millisecond), false) {
			t.Fatalf("step %d: failing herdr must not back off herdr-core", i)
		}
		if b.skip(host.Herdr, now.Add(want), false) {
			t.Fatalf("step %d: expected due at %s", i, want)
		}
		now = now.Add(want)
	}

	// A watcher kick bypasses and clears backoff immediately.
	b.record(host.Herdr, true, now)
	if !b.skip(host.Herdr, now.Add(time.Second), false) {
		t.Fatal("expected skip before kick")
	}
	if b.skip(host.Herdr, now.Add(time.Second), true) {
		t.Fatal("watcher kick must bypass backoff immediately")
	}
	if b.skip(host.Herdr, now.Add(2*time.Second), false) {
		t.Fatal("watcher kick must reset backoff")
	}

	// A successful refresh resets backoff so the next failure starts at pollFailBackoffFirst again.
	b.record(host.Herdr, true, now)
	b.record(host.Herdr, true, now.Add(2*time.Second))
	b.record(host.Herdr, false, now.Add(6*time.Second))
	b.record(host.Herdr, true, now.Add(7*time.Second))
	if b.skip(host.Herdr, now.Add(9*time.Second), false) {
		t.Fatal("backoff after reset must start at 2s")
	}
}

func TestRefreshHostsWithFailuresReportsOnlyFailingHosts(t *testing.T) {
	n, _, _ := herdrNode(t)
	failErr := fmt.Errorf("herdr socket unavailable")
	hFail := &inventoryHost{bareHost: bareHost{kind: host.Herdr}, snapshotErr: failErr, listErr: failErr}
	hNotRunning := &inventoryHost{bareHost: bareHost{kind: host.HerdrCore}, snapshotErr: host.ErrNotRunning, listErr: host.ErrNotRunning}
	hOK := &inventoryHost{bareHost: bareHost{kind: host.Orca}}
	n.hosts = host.NewRegistry(hFail, hNotRunning, hOK)

	failed, err := n.refreshHostsWithFailures(context.Background())
	if err != nil {
		t.Fatalf("unexpected error when some hosts answered: %v", err)
	}
	if !failed[host.Herdr] {
		t.Fatalf("expected failing host to be marked failed: %v", failed)
	}
	if failed[host.HerdrCore] || failed[host.Orca] {
		t.Fatalf("answered or ErrNotRunning hosts must not be marked failed: %v", failed)
	}
}
