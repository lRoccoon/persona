package link

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/netaddr"
)

func TestAutomaticDirectRaceChoosesOverlappingRTT(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eps := []Endpoint{{URL: "first", Kind: "ipv6"}, {URL: "second", Kind: "name"}, {URL: "third", Kind: "ipv4"}}
		start := time.Now()
		started := make(chan time.Duration, len(eps))
		dropped := make(chan string, len(eps))
		samples := make(map[Endpoint]time.Duration)
		_, winner, err := raceCandidates(t.Context(), eps, true, directGroups(eps), func(ep Endpoint, elapsed time.Duration) {
			samples[ep] = elapsed
		}, func(ctx context.Context, ep Endpoint, i int) (string, error) {
			started <- time.Since(start)
			select {
			case <-time.After([]time.Duration{230, 50, 10}[i-1] * time.Millisecond):
				return ep.URL, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}, func(v string) { dropped <- v })
		requireNoError(t, err)
		requireEqual(t, winner, eps[1])
		requireEqual(t, time.Since(start), 250*time.Millisecond)
		requireEqual(t, <-started, time.Duration(0))
		requireEqual(t, <-started, 200*time.Millisecond)
		requireEqual(t, len(started), 0)
		requireEqual(t, <-dropped, eps[0].URL)
		requireEqual(t, samples[eps[0]], 230*time.Millisecond)
		requireEqual(t, samples[eps[1]], 50*time.Millisecond)
	})
}

func TestAutomaticDirectPreservesPostUpgradeCloseStatus(t *testing.T) {
	for _, code := range []websocket.StatusCode{CloseRevoked, CloseReplaced, websocket.StatusGoingAway} {
		t.Run(code.String(), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != Path {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err == nil {
					_ = conn.Close(code, "test close")
				}
			}))
			t.Cleanup(server.Close)
			ssh := newSSHHarness(t)
			cfg := &Config{FP: pinOf(server), Proxy: ProxyOff,
				Endpoints: []Endpoint{{URL: server.URL, Kind: "name"}, {URL: server.URL + "/other", Kind: "name"}},
				SSH:       &SSH{Server: "user@example.com", Target: "localhost:443"}}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			candidate, err := dialActive(ctx, cfg, ssh.bin, "", nil)
			if candidate != nil {
				candidate.closeNow()
				t.Fatal("closed control connection was selected")
			}
			requireEqual(t, websocket.CloseStatus(err), code)
			requireEqual(t, len(ssh.runs()), 0)
		})
	}
}

func TestAutomaticDirectRaceStopsAtFirstFastRouteOrBoundedWindow(t *testing.T) {
	for _, test := range []struct {
		name             string
		first, second    time.Duration
		wantFinish       time.Duration
		wantSecondStarts bool
	}{
		{"no stagger cost for fast winner", 20, 600, 20, false},
		{"comparison cannot exceed the stagger", 500, 600, 700, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				eps := []Endpoint{{URL: "a", Kind: "name"}, {URL: "b", Kind: "name"}}
				start := time.Now()
				secondStarted := make(chan struct{}, 1)
				_, winner, err := raceCandidates(t.Context(), eps, true, directGroups(eps), nil,
					func(ctx context.Context, ep Endpoint, ordinal int) (struct{}, error) {
						delay := test.first
						if ordinal == 2 {
							delay = test.second
							secondStarted <- struct{}{}
						}
						select {
						case <-time.After(delay * time.Millisecond):
							return struct{}{}, nil
						case <-ctx.Done():
							return struct{}{}, ctx.Err()
						}
					}, func(struct{}) {})
				requireNoError(t, err)
				requireEqual(t, winner, eps[0])
				requireEqual(t, time.Since(start), test.wantFinish*time.Millisecond)
				requireEqual(t, len(secondStarted) == 1, test.wantSecondStarts)
			})
		})
	}
}

func TestDirectNetworkScopeUsesInterfaceIdentityAndIPv6Prefix(t *testing.T) {
	v4 := netaddr.Addr{IP: netip.MustParseAddr("192.0.2.1"), InterfaceIndex: 1, InterfaceFlags: net.FlagUp}
	v6 := netaddr.Addr{IP: netip.MustParseAddr("2001:db8::1"), InterfaceIndex: 1, InterfaceFlags: net.FlagUp}
	original := directInterfaceNetwork([]netaddr.Addr{v4, v6}, nil)
	requireThat(t, original != "", "network key is empty")
	v6.IP = netip.MustParseAddr("2001:db8::2")
	requireEqual(t, directInterfaceNetwork([]netaddr.Addr{v6, v4, v6}, nil), original)
	v4.InterfaceIndex, v6.InterfaceIndex = 2, 2
	requireThat(t, directInterfaceNetwork([]netaddr.Addr{v4, v6}, nil) != original, "different interfaces reused the same network key")
	v4.InterfaceFlags, v6.InterfaceFlags = 0, 0
	requireEqual(t, directInterfaceNetwork([]netaddr.Addr{v4, v6}, nil), "")
}

func TestAutomaticDirectRaceRetainsLANAndManualHeadStarts(t *testing.T) {
	for _, first := range []Endpoint{{URL: "a", Kind: "lan"}, {URL: "a", Kind: "name", Manual: true}} {
		synctest.Test(t, func(t *testing.T) {
			eps := Ranked([]Endpoint{{URL: "b", Kind: "name"}, first, {URL: "c", Kind: "name"}})
			start := time.Now()
			started := make(chan int, len(eps))
			_, winner, err := raceCandidates(t.Context(), eps, true, directGroups(eps), nil,
				func(ctx context.Context, ep Endpoint, i int) (string, error) {
					started <- i
					select {
					case <-time.After(250 * time.Millisecond):
						return ep.URL, nil
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}, func(string) {})
			requireNoError(t, err)
			requireEqual(t, winner, first)
			requireEqual(t, time.Since(start), 250*time.Millisecond)
			requireEqual(t, <-started, 1)
			requireEqual(t, len(started), 0)
		})
	}
}

func TestDirectHistoryKeepsNetworkAndManualOrder(t *testing.T) {
	lan := Endpoint{URL: "lan", Kind: "lan"}
	a := Endpoint{URL: "a", Kind: "ipv6"}
	b := Endpoint{URL: "b", Kind: "ipv6"}
	manual := Endpoint{URL: "manual", Kind: "name", Manual: true}
	c := Endpoint{URL: "c", Kind: "name"}
	d := Endpoint{URL: "d", Kind: "ipv4"}
	eps := []Endpoint{lan, a, b, manual, c, d}
	var memory directRouteMemory
	first, second := memory.history("first"), memory.history("second")
	first.observe(a, 100*time.Millisecond, 0)
	first.observe(b, 200*time.Millisecond, 0)
	requireEqual(t, first.observe(b, 100*time.Millisecond, 0).dial, 150*time.Millisecond)
	first.observe(d, 15*time.Millisecond, 0)
	first.preferred = b
	ordered := Ranked(eps)
	first.order(ordered, directGroups(ordered))
	requireSlice(t, ordered, []Endpoint{lan, b, a, manual, d, c})
	ordered = Ranked(eps)
	second.order(ordered, directGroups(ordered))
	requireSlice(t, ordered, eps)
	requireThat(t, memory.history("first") == first, "returning to a known network lost its preference")
	requireSlice(t, directPeers(eps, b), []Endpoint{a, b})
	requireSlice(t, directPeers(eps, d), []Endpoint{c, d})
	requireThat(t, directPeers(eps, lan) == nil && directPeers(eps, manual) == nil, "LAN or manual endpoint became eligible for RTT upgrades")
	for i := range directNetworkLimit + 2 {
		memory.history(string(rune('A' + i)))
	}
	requireEqual(t, len(memory.networks), directNetworkLimit)
}

func TestDirectRecheckRequiresSameConsecutiveMaterialGain(t *testing.T) {
	a, b, c := Endpoint{URL: "a"}, Endpoint{URL: "b"}, Endpoint{URL: "c"}
	peers := []Endpoint{a, b, c}
	for _, test := range []struct {
		name   string
		rounds [][3]int
		want   []Endpoint
	}{
		{"inclusive gain", [][3]int{{200, 150, 0}, {200, 150, 0}}, []Endpoint{{}, b}},
		{"below absolute gain", [][3]int{{120, 71, 0}, {120, 71, 0}}, []Endpoint{{}, {}}},
		{"below relative gain", [][3]int{{400, 301, 0}, {400, 301, 0}}, []Endpoint{{}, {}}},
		{"fresh gain without smoothed gain", [][3]int{{200, 800, 0}, {200, 100, 0}, {200, 100, 0}}, []Endpoint{{}, {}, {}}},
		{"one check breaks the streak", [][3]int{{200, 90, 0}, {200, 200, 0}, {200, 90, 0}, {200, 90, 0}}, []Endpoint{{}, {}, {}, b}},
		{"different challenger breaks the streak", [][3]int{{200, 90, 0}, {200, 0, 70}, {200, 0, 70}}, []Endpoint{{}, {}, c}},
		{"active failure twice", [][3]int{{0, 100, 0}, {0, 130, 0}}, []Endpoint{{}, b}},
		{"recovery starts a new streak", [][3]int{{0, 100, 0}, {240, 100, 0}, {0, 100, 0}, {0, 100, 0}}, []Endpoint{{}, {}, {}, b}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var streak directRecheck
			history := (&directRouteMemory{}).history("network")
			for i, round := range test.rounds {
				times := make([]time.Duration, len(peers))
				for j, millis := range round {
					times[j] = time.Duration(millis) * time.Millisecond
				}
				requireEqual(t, streak.confirm(history, a, peers, times), test.want[i])
			}
		})
	}
}
