package link

import (
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestDirectRecheckVerifiesMeshIdentityAndAdoptsAnAcceptedSocket(t *testing.T) {
	hub := newSSHTestHub(t, "")
	var activeChecks, alternateChecks, verifiedChecks atomic.Int32
	var inMesh atomic.Bool
	wrongHubChecked := make(chan struct{})
	refused := make(chan struct{})
	closedAfterUpgrade := make(chan struct{})
	upgradeStarted := make(chan struct{})
	releaseUpgrade := make(chan struct{})
	active := newHandoffServer(t, hub, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case healthPath:
			checkEqual(t, r.Header.Get("Authorization"), "")
			activeChecks.Add(1)
			http.Error(w, "health unavailable", http.StatusServiceUnavailable)
		case Path:
			serveDirectHandoffLink(t, hub, w, r, nil, nil)
		default:
			http.NotFound(w, r)
		}
	})
	accepted := make(chan *websocket.Conn, 1)
	var attempts atomic.Int32
	alternate := newHandoffServer(t, hub, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case healthPath:
			checkEqual(t, r.Header.Get("Authorization"), "")
			w.Header().Set("Content-Type", "application/json")
			if inMesh.Load() {
				verifiedChecks.Add(1)
				_, _ = w.Write([]byte(`{"ok":true,"hub_id":"member","center":{"hub_id":"hub"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"hub_id":"foreign","center":{"hub_id":"unrelated"}}`))
			if alternateChecks.Add(1) == 3 {
				close(wrongHubChecked)
			}
		case Path:
			if alternateChecks.Load() == 0 {
				http.Error(w, "unavailable during initial dial", http.StatusServiceUnavailable)
				return
			}
			if verifiedChecks.Load() < 2 || activeChecks.Load() < 2 {
				t.Error("alternate WebSocket dialed without two verified health checks")
				http.Error(w, "unverified route", http.StatusServiceUnavailable)
				return
			}
			switch attempts.Add(1) {
			case 1:
				http.Error(w, "WebSocket unavailable", http.StatusServiceUnavailable)
				close(refused)
				return
			case 2:
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("the interrupted candidate did not upgrade: %v", err)
					return
				}
				_ = c.CloseNow()
				close(closedAfterUpgrade)
				return
			case 3:
				close(upgradeStarted)
				select {
				case <-releaseUpgrade:
				case <-r.Context().Done():
					return
				}
			}
			serveDirectHandoffLink(t, hub, w, r, func(c *websocket.Conn) { trySend(accepted, c) }, nil)
		default:
			http.NotFound(w, r)
		}
	})

	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "hub", Machine: "machine", Token: "jd_ssh", FP: hub.pin, Proxy: ProxyOff,
		Endpoints: []Endpoint{{URL: active.URL, Kind: "name"}, {URL: alternate.URL, Kind: "name"}},
	})
	sameNetwork := routeTestAddresses("192.0.2.5/24", "127.0.0.1/8")
	otherNetwork := routeTestAddresses("198.51.100.5/24", "127.0.0.1/8")
	var changedNetwork atomic.Bool
	redial := make(chan struct{}, 1)
	status, cancel, done := startReportingRun(Options{
		Path: path, Redial: redial, directRecheckEvery: 25 * time.Millisecond,
		routeAddrs: func() ([]net.Addr, error) {
			if changedNetwork.Load() {
				return otherNetwork()
			}
			return sameNetwork()
		},
	}, 128)
	t.Cleanup(func() { stopDirectHandoffRun(t, cancel, done) })
	first := waitFor(t, status, inState("connected"))
	requireEqual(t, first.Address, active.URL)
	old := receiveWithin(t, hub.links, 5*time.Second, "the active route did not receive hello")
	receiveWithin(t, wrongHubChecked, 5*time.Second, "the alternate was not probed for three rounds")
	requireEqual(t, attempts.Load(), 0)
	requireOpen(t, old.ended, "health response from another hub displaced the active route")

	inMesh.Store(true)
	receiveWithin(t, refused, 5*time.Second, "no verified candidate reached the WebSocket")
	receiveWithin(t, closedAfterUpgrade, 5*time.Second, "no verified candidate closed after upgrading")
	receiveWithin(t, upgradeStarted, 5*time.Second, "the verified candidate was not tried again")
	requireOpen(t, old.ended, "a refused, closed or pending WebSocket displaced the active route")
	close(releaseUpgrade)
	switched := waitFor(t, status, func(s Status) bool { return s.State == "connected" && s.Conn != first.Conn })
	requireEqual(t, switched.Address, alternate.URL)
	next := receiveWithin(t, hub.links, 5*time.Second, "the alternate did not receive hello")
	requireEqual(t, next.conn, receiveWithin(t, accepted, 5*time.Second, "the candidate socket was not accepted"))
	receiveWithin(t, old.ended, 5*time.Second, "the replaced route stayed open")

	redial <- struct{}{}
	reconnected := waitFor(t, status, func(s Status) bool { return s.State == "connected" && s.Conn != switched.Conn })
	requireEqual(t, reconnected.Address, alternate.URL)
	receiveWithin(t, hub.links, 5*time.Second, "the alternate did not finish reconnecting")
	changedNetwork.Store(true)
	redial <- struct{}{}
	fresh := waitFor(t, status, func(s Status) bool { return s.State == "connected" && s.Conn != reconnected.Conn })
	requireEqual(t, fresh.Address, active.URL)
	receiveWithin(t, hub.links, 5*time.Second, "the default route did not finish reconnecting")

	changedNetwork.Store(false)
	redial <- struct{}{}
	returned := waitFor(t, status, func(s Status) bool { return s.State == "connected" && s.Conn != fresh.Conn })
	requireEqual(t, returned.Address, alternate.URL)
	receiveWithin(t, hub.links, 5*time.Second, "the returning network's preferred route did not finish reconnecting")
}

func TestDirectRecheckPokeRefreshesAnInflightProbe(t *testing.T) {
	hub := newSSHTestHub(t, "")
	networks := []func() ([]net.Addr, error){
		routeTestAddresses("192.0.2.5/24", "127.0.0.1/8"),
		routeTestAddresses("198.51.100.5/24", "127.0.0.1/8"),
		routeTestAddresses("203.0.113.5/24", "127.0.0.1/8"),
	}
	var network atomic.Int32
	var probes atomic.Int32
	started := make(chan int32, 2)
	release := make(chan struct{})
	alternate := newHandoffServer(t, hub, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != healthPath {
			http.NotFound(w, r)
			return
		}
		trySend(started, network.Load())
		if probes.Add(1) == 1 {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"hub_id":"hub"}`))
	})

	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "hub", Machine: "machine", Token: "jd_ssh", FP: hub.pin, Proxy: ProxyOff,
		Endpoints: []Endpoint{{URL: hub.srv.URL, Kind: "name"}, {URL: alternate.URL, Kind: "name"}},
	})
	check := make(chan struct{})
	status, cancel, done := startReportingRun(Options{
		Path: path, Check: check, directRecheckEvery: time.Hour,
		routeAddrs: func() ([]net.Addr, error) { return networks[network.Load()]() },
	}, 128)
	t.Cleanup(func() { stopDirectHandoffRun(t, cancel, done) })
	requireEqual(t, waitFor(t, status, inState("connected")).Address, hub.srv.URL)
	active := receiveWithin(t, hub.links, 5*time.Second, "the initial route did not receive hello")
	poke := func() {
		t.Helper()
		select {
		case check <- struct{}{}:
		case <-time.After(5 * time.Second):
			t.Fatal("the link monitor did not receive PokeCheck")
		}
	}
	poke() // The monitor has installed its ticker and recorded the initial network.
	network.Store(1)
	poke()
	requireEqual(t, receiveWithin(t, started, 5*time.Second, "the first network change did not start a probe"), 1)
	network.Store(2)
	poke()
	close(release)
	requireEqual(t, receiveWithin(t, started, 5*time.Second, "the pending network change did not start a fresh probe"), 2)
	requireOpen(t, active.ended, "PokeCheck displaced a live route while an alternate was being checked")
}
