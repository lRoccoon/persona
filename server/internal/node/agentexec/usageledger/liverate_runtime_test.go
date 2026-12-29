package usageledger

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// newRuntimeTestMeter builds a live meter whose ring clock is pinned, so the
// runtime-report path is asserted on the same deterministic grid as file records.
func newRuntimeTestMeter(t *testing.T, now time.Time) (*Meter, *time.Time) {
	t.Helper()
	l, clock := newTestLive(t, now)
	m := NewMeter()
	m.Live = l
	return m, clock
}

// TestMeterObserveRuntimeFeedsLiveWindow proves a buffered runtime usage report
// lands in the same five-second ring and yields output TPS, approximate RPM and
// active sessions exactly like a file-metered record.
func TestMeterObserveRuntimeFeedsLiveWindow(t *testing.T) {
	now := liveBase
	m, _ := newRuntimeTestMeter(t, now)

	// Latest complete bucket T-5: two runtime sessions, one request each.
	m.ObserveRuntime(liveNanos(now.Unix()-4), "toy-model", "toy-launcher", "s1", 100, 200, 1700, 60)
	m.ObserveRuntime(liveNanos(now.Unix()-3), "toy-model", "toy-launcher", "s2", 50, 50, 900, 40)
	// An older request inside the 180s window adds to average RPM/output.
	m.ObserveRuntime(liveNanos(now.Unix()-9), "toy-model", "toy-launcher", "s1", 100, 0, 900, 50)

	rep := m.Live.Snapshot(now, proto.LiveRateWindowDefaultSeconds)
	if rep.LatestTPS != 20 { // 100 output tokens / 5s
		t.Fatalf("LatestTPS = %v, want 20", rep.LatestTPS)
	}
	if rep.ActiveSessions != 2 {
		t.Fatalf("ActiveSessions = %d, want 2", rep.ActiveSessions)
	}
	if rep.LatestRPM != 3 { // three requests within the trailing 60s span
		t.Fatalf("LatestRPM = %v, want 3", rep.LatestRPM)
	}
	if abs(rep.AvgRPM-3*60.0/180.0) > 1e-9 {
		t.Fatalf("AvgRPM = %v, want %v", rep.AvgRPM, 3*60.0/180.0)
	}
	// Trailing 60s covers T-10 and T-5:
	// in=250, cw=250, cr=3500, out=150 => total=4150, non_cache=650, prompt=4000, hit=3500/4000=0.875.
	if !rep.TotalTokensSupported || rep.LatestTotalTPM != 4150 || rep.LatestNonCacheTPM != 650 {
		t.Fatalf("LatestTotalTPM/LatestNonCacheTPM = %v/%v, want 4150/650", rep.LatestTotalTPM, rep.LatestNonCacheTPM)
	}
	if rep.LatestCacheHitRate == nil || abs(*rep.LatestCacheHitRate-0.875) > 1e-9 {
		t.Fatalf("LatestCacheHitRate = %v, want 0.875", rep.LatestCacheHitRate)
	}
	if rep.Points[35] != 20 || rep.RPMPoints[35] != 24 || rep.Sessions[35] != 2 ||
		rep.TotalTPMPoints[35] != 4150 || rep.NonCacheTPMPoints[35] != 650 {
		t.Fatalf("last series point = %v/%v/%v/%v/%v",
			rep.Points[35], rep.RPMPoints[35], rep.Sessions[35], rep.TotalTPMPoints[35], rep.NonCacheTPMPoints[35])
	}
	var models map[string]proto.LiveRateBreakdown
	for _, b := range rep.Models {
		if models == nil {
			models = map[string]proto.LiveRateBreakdown{}
		}
		models[b.Name] = b
	}
	if models["toy-model"].Output != 150 || models["toy-model"].Requests != 3 ||
		models["toy-model"].TotalTokens != 4150 || models["toy-model"].NonCacheTokens != 650 {
		t.Fatalf("runtime model breakdown = %+v", models["toy-model"])
	}
}

// TestMeterObserveRuntimeMultipleSessions counts each distinct session once per
// bucket even when it reports repeatedly.
func TestMeterObserveRuntimeMultipleSessions(t *testing.T) {
	now := liveBase
	m, _ := newRuntimeTestMeter(t, now)
	for _, session := range []string{"a", "b", "c"} {
		m.ObserveRuntime(liveNanos(now.Unix()-4), "m", "l", session, 0, 0, 0, 10)
		m.ObserveRuntime(liveNanos(now.Unix()-3), "m", "l", session, 0, 0, 0, 10) // same bucket+session
	}
	rep := m.Live.Snapshot(now, proto.LiveRateWindowDefaultSeconds)
	if rep.ActiveSessions != 3 {
		t.Fatalf("ActiveSessions = %d, want 3", rep.ActiveSessions)
	}
	if rep.LatestTPS != 12 { // 6 events * 10 tokens / 5s
		t.Fatalf("LatestTPS = %v, want 12", rep.LatestTPS)
	}
	if rep.LatestRPM != 6 { // six accepted requests in the trailing minute
		t.Fatalf("LatestRPM = %v, want 6", rep.LatestRPM)
	}
}

// TestMeterObserveRuntimeWindowExpiry shows runtime activity leaves the
// snapshot grid once it ages out of the queried window and is pruned from the
// retained ring after the retention horizon.
func TestMeterObserveRuntimeWindowExpiry(t *testing.T) {
	now := liveBase
	m, clock := newRuntimeTestMeter(t, now)
	m.ObserveRuntime(liveNanos(now.Unix()-4), "m", "l", "s1", 10, 20, 30, 100)

	// Advance past the default 180s query window: the bucket is off the grid.
	*clock = now.Add(181 * time.Second)
	rep := m.Live.Snapshot(*clock, proto.LiveRateWindowDefaultSeconds)
	if rep.ActiveSessions != 0 || rep.LatestTPS != 0 || rep.LatestRPM != 0 {
		t.Fatalf("expired runtime activity still reported: sessions=%d tps=%v rpm=%v",
			rep.ActiveSessions, rep.LatestTPS, rep.LatestRPM)
	}

	// Advance beyond the 30-minute retention ring; drain prunes the bucket.
	*clock = now.Add(31 * time.Minute)
	if fr := m.Live.drain(*clock); fr != nil {
		for _, b := range fr.Buckets {
			if b.Out != 0 || b.Req != 0 {
				t.Fatalf("retained expired bucket %+v", b)
			}
		}
	}
	if len(m.Live.buckets) != 0 {
		t.Fatalf("ring not pruned after retention: %d buckets", len(m.Live.buckets))
	}
}

// fakeRuntimeSource is a RuntimeLiveSource the frame helper drains.
type fakeRuntimeSource struct {
	obs []struct {
		atNanos    int64
		model      string
		launcher   string
		session    string
		in         int64
		cacheWrite int64
		cacheRead  int64
		out        int64
	}
	drained int
}

func (f *fakeRuntimeSource) DrainLive(emit func(int64, string, string, string, int64, int64, int64, int64)) {
	for _, o := range f.obs {
		emit(o.atNanos, o.model, o.launcher, o.session, o.in, o.cacheWrite, o.cacheRead, o.out)
	}
	f.drained++
}

// TestMeterLiveFrameFromRuntimeDrainsBeforeFrame proves the source is drained
// into the ring before the frame is rendered, so the same tick carries runtime
// activity, and a nil source is a safe no-op.
func TestMeterLiveFrameFromRuntimeDrainsBeforeFrame(t *testing.T) {
	now := liveBase
	m, _ := newRuntimeTestMeter(t, now)
	src := &fakeRuntimeSource{obs: []struct {
		atNanos    int64
		model      string
		launcher   string
		session    string
		in         int64
		cacheWrite int64
		cacheRead  int64
		out        int64
	}{{liveNanos(now.Unix() - 4), "m", "l", "s1", 100, 200, 300, 50}}}

	fr := m.LiveFrameFromRuntime(now, src)
	if src.drained != 1 {
		t.Fatalf("source drained %d times, want 1", src.drained)
	}
	if fr == nil || !fr.Full || !fr.TotalTokens || len(fr.Buckets) != 1 ||
		fr.Buckets[0].In != 100 || fr.Buckets[0].CacheWrite != 200 || fr.Buckets[0].CacheRead != 300 ||
		fr.Buckets[0].Out != 50 || fr.Buckets[0].Req != 1 {
		t.Fatalf("frame did not carry drained runtime observation: %+v", fr)
	}
	if m.LiveFrameFromRuntime(now, nil) != nil {
		t.Fatal("nil source with no changes must stay silent")
	}
}

// TestMeterObserveRuntimeNilSafe keeps historical/backfill meters (no ring) and
// nil meters from panicking.
func TestMeterObserveRuntimeNilSafe(t *testing.T) {
	var m *Meter
	m.ObserveRuntime(1, "m", "l", "s", 1, 2, 3, 10) // nil receiver
	NewMeter().ObserveRuntime(1, "m", "l", "s", 1, 2, 3, 10)
}

// TestMeterObserveRuntimeConcurrent races runtime observations against snapshot
// and drain access.
func TestMeterObserveRuntimeConcurrent(t *testing.T) {
	now := liveBase
	m, _ := newRuntimeTestMeter(t, now)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				m.ObserveRuntime(liveNanos(now.Unix()-int64(i%300)), "m", "l", "s"+strconv.Itoa(g), int64(i), int64(i*2), int64(i*10), int64(i))
			}
		}(g)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = m.Live.Snapshot(now, 180)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = m.Live.drain(now)
		}
	}()
	wg.Wait()
}
