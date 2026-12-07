package link

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/netaddr"
)

const (
	directRecheckEvery = 5 * time.Minute
	directNetworkLimit = 8
	directSampleLimit  = 32
)

// Automatic public ingress candidates can compete across address families. A LAN or manual
// endpoint keeps its Ranked position and separates the candidates on either side of it.
func automaticDirect(ep Endpoint) bool {
	return !ep.Manual && (ep.Kind == "ipv6" || ep.Kind == "name" || ep.Kind == "ipv4")
}

func directGroups(ranked []Endpoint) []int {
	var groups []int
	for start := 0; start+1 < len(ranked); {
		if !automaticDirect(ranked[start]) {
			start++
			continue
		}
		end := start + 1
		for end < len(ranked) && automaticDirect(ranked[end]) {
			end++
		}
		if end-start > 1 {
			if groups == nil {
				groups = make([]int, len(ranked))
			}
			for i := start; i < end; i++ {
				groups[i] = start + 1
			}
		}
		start = end
	}
	return groups
}

func directPeers(eps []Endpoint, active Endpoint) []Endpoint {
	if !automaticDirect(active) || len(eps) < 2 {
		return nil
	}
	ranked := Ranked(eps)
	groups := directGroups(ranked)
	i := slices.Index(ranked, active)
	if i < 0 || groups == nil || groups[i] == 0 {
		return nil
	}
	start := groups[i] - 1
	end := i + 1
	for end < len(groups) && groups[end] == groups[i] {
		end++
	}
	return ranked[start:end]
}

// The active loop and its joined monitor use this cache in turn. It has no disk format.
type directRouteMemory struct {
	networks map[string]*directHistory
}

func systemDirectNetwork() string { return directInterfaceNetwork(netaddr.List()) }

// Include interface identity as well as addresses so identical subnets on different
// interfaces do not share preferences. IPv6 privacy rotation preserves the /64.
func directInterfaceNetwork(addrs []netaddr.Addr, err error) string {
	if err != nil {
		return ""
	}
	type routeInterface struct {
		index int
		name  string
		addr  string
	}
	var observed []routeInterface
	for _, a := range addrs {
		ip := a.IP.Unmap().WithZone("")
		if a.InterfaceFlags&net.FlagUp == 0 || !ip.IsGlobalUnicast() {
			continue
		}
		address := ip.String()
		if ip.Is6() {
			address = netip.PrefixFrom(ip, 64).Masked().String()
		}
		observed = append(observed, routeInterface{a.InterfaceIndex, a.Interface, address})
	}
	if len(observed) == 0 {
		return ""
	}
	slices.SortFunc(observed, func(a, b routeInterface) int {
		return cmp.Or(cmp.Compare(a.index, b.index), cmp.Compare(a.name, b.name), cmp.Compare(a.addr, b.addr))
	})
	// This key stays in memory and is never logged or written to disk.
	var key []byte
	for _, entry := range slices.Compact(observed) {
		key = fmt.Appendf(key, "%d/%q/%s\n", entry.index, entry.name, entry.addr)
	}
	return sha256Hex(key)
}

type directHistory struct {
	used      time.Time
	preferred Endpoint
	routes    map[Endpoint]directSample
}

type directSample struct {
	used         time.Time
	dial, health time.Duration
}

func (m *directRouteMemory) history(network string) *directHistory {
	if network == "" {
		return nil
	}
	if m.networks == nil {
		m.networks = make(map[string]*directHistory)
	}
	h := m.networks[network]
	if h == nil {
		if len(m.networks) == directNetworkLimit {
			var oldest string
			for key, candidate := range m.networks {
				if oldest == "" || candidate.used.Before(m.networks[oldest].used) {
					oldest = key
				}
			}
			delete(m.networks, oldest)
		}
		h = &directHistory{routes: make(map[Endpoint]directSample)}
		m.networks[network] = h
	}
	h.used = time.Now()
	return h
}

func (h *directHistory) order(ranked []Endpoint, groups []int) {
	if h == nil {
		return
	}
	for i := 0; i < len(groups); {
		if groups[i] == 0 {
			i++
			continue
		}
		end := i + 1
		for end < len(groups) && groups[end] == groups[i] {
			end++
		}
		slices.SortStableFunc(ranked[i:end], func(a, b Endpoint) int {
			if a == b {
				return 0
			}
			if a == h.preferred {
				return -1
			}
			if b == h.preferred {
				return 1
			}
			x, y := h.routes[a], h.routes[b]
			if x.health > 0 && y.health > 0 {
				return cmp.Compare(x.health, y.health)
			}
			if (x.health > 0) != (y.health > 0) {
				return cmp.Compare(y.health, x.health)
			}
			if (x.dial > 0) != (y.dial > 0) {
				return cmp.Compare(y.dial, x.dial)
			}
			return cmp.Compare(x.dial, y.dial)
		})
		i = end
	}
}

// Keep upgrade and health timings separate: they exercise different handlers on the hub.
func (h *directHistory) observe(ep Endpoint, dial, health time.Duration) directSample {
	if h == nil {
		return directSample{dial: dial, health: health}
	}
	sample, present := h.routes[ep]
	if !present && len(h.routes) == directSampleLimit {
		var oldest Endpoint
		for key, candidate := range h.routes {
			if oldest.URL == "" || candidate.used.Before(h.routes[oldest].used) {
				oldest = key
			}
		}
		delete(h.routes, oldest)
	}
	sample.used = time.Now()
	sample.dial, sample.health = ewma(sample.dial, dial), ewma(sample.health, health)
	h.routes[ep] = sample
	return sample
}

func ewma(previous, sample time.Duration) time.Duration {
	if previous == 0 {
		return sample
	}
	if sample == 0 {
		return previous
	}
	return previous + (sample-previous)/2
}

type directRecheck struct {
	challenger Endpoint
	failed     bool
}

// A healthy active route needs a material gain in both the current and smoothed measurements.
// An unhealthy one needs two failed active probes and two successes from the same alternative.
func (r *directRecheck) confirm(h *directHistory, active Endpoint, peers []Endpoint, times []time.Duration) Endpoint {
	averages := make([]time.Duration, len(peers))
	current := slices.Index(peers, active)
	for i, elapsed := range times {
		if elapsed > 0 {
			averages[i] = h.observe(peers[i], 0, elapsed).health
		}
	}
	next := directRecheck{failed: times[current] == 0}
	var best time.Duration
	for i, average := range averages {
		if i == current || average == 0 || best != 0 && best <= average {
			continue
		}
		if next.failed || (directGain(times[current], times[i]) && directGain(averages[current], average)) {
			next.challenger, best = peers[i], average
		}
	}
	if next.challenger.URL != "" && *r == next {
		*r = directRecheck{}
		return next.challenger
	}
	*r = next
	return Endpoint{}
}

func directGain(active, alternative time.Duration) bool {
	gain := active - alternative
	return gain >= 50*time.Millisecond && gain >= (active+3)/4
}

type directCheckScope struct {
	network    string
	generation uint64
	peers      []Endpoint
}

func (s directCheckScope) equal(other directCheckScope) bool {
	return s.network == other.network && s.generation == other.generation && slices.Equal(s.peers, other.peers)
}

// Probe each route on a fresh TLS connection. A bounded round keeps even a long list of failing
// addresses from holding a check open, and sends no link credentials or WebSocket hello.
func measureDirect(ctx context.Context, c *Config, eps []Endpoint, active Endpoint) []time.Duration {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	client := hubClient(c, nil, nil)
	client.Transport.(*http.Transport).DisableKeepAlives = true
	defer client.CloseIdleConnections()
	times := make([]time.Duration, len(eps))
	current := slices.Index(eps, active)
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(len(eps), maxParallelDials) {
		workers.Go(func() {
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(eps) {
					return
				}
				// Always give the active endpoint a slot, even if the round cannot reach every alternative.
				switch i {
				case 0:
					i = current
				case current:
					i = 0
				}
				start := time.Now()
				if verifiedDirectHealth(ctx, client, c.Hub, eps[i]) {
					times[i] = time.Since(start)
				}
			}
		})
	}
	workers.Wait()
	return times
}

func verifiedDirectHealth(ctx context.Context, client *http.Client, hub string, ep Endpoint) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.URL+healthPath, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Host == "" || req.URL.User != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return false
	}
	var health struct {
		OK     bool   `json:"ok"`
		Hub    string `json:"hub_id"`
		Center struct {
			Hub string `json:"hub_id"`
		} `json:"center"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health) == nil && health.OK &&
		(hub == "" || health.Hub == hub || health.Hub != "" && health.Center.Hub == hub)
}
