package usageledger

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"pgregory.net/rapid"
)

// A fixed five-second-aligned clock.
var liveBase = time.Unix(1_800_000_000, 0) // divisible by 5

func liveNanos(sec int64) int64 { return sec * int64(time.Second) }

func newTestLive(t *testing.T, now time.Time) (*LiveRate, *time.Time) {
	t.Helper()
	clock := now
	l := newLiveRateAt(func() time.Time { return clock })
	return l, &clock
}

func TestLiveRateBucketAlignment(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// T-4 and T-5 both land in the bucket starting T-5; T-6 lands in T-10.
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 100, 200, 300, 10, true)
	l.observe(liveNanos(now.Unix()-5), "m", "claude", "s1", 50, 0, 500, 20, true)
	l.observe(liveNanos(now.Unix()-6), "m", "claude", "s2", 0, 10, 0, 7, false)

	if got := l.buckets[now.Unix()-5]; got == nil {
		t.Fatalf("missing bucket %d", now.Unix()-5)
	} else if got.in != 150 || got.cacheWrite != 200 || got.cacheRead != 800 || got.out != 30 || got.req != 2 || len(got.sessions) != 1 {
		t.Fatalf("unexpected T-5 bucket %+v", got)
	}
	older := l.buckets[now.Unix()-10]
	if older == nil || older.cacheWrite != 10 || older.out != 7 || older.req != 0 || len(older.sessions) != 1 {
		t.Fatalf("unexpected T-10 bucket %+v", older)
	}
}

func TestLiveRateSnapshotMetrics(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// Latest complete bucket T-5: 100 output tokens, 2 requests, 2 sessions.
	l.observe(liveNanos(now.Unix()-4), "claude", "claude", "s1", 100, 200, 1700, 60, true)
	l.observe(liveNanos(now.Unix()-3), "codex", "codex", "s2", 50, 0, 950, 40, true)
	// Bucket T-10 (also inside the 180s window): 50 output tokens, 1 request.
	l.observe(liveNanos(now.Unix()-9), "claude", "claude", "s1", 100, 100, 800, 50, true)

	rep := l.Snapshot(now, proto.LiveRateWindowDefaultSeconds)
	if rep.WindowSeconds != 180 || rep.BucketSeconds != 5 {
		t.Fatalf("bad window meta %+v", rep)
	}
	if rep.SeriesStartedAt != now.Unix()-180 || rep.SeriesEndedAt != now.Unix() {
		t.Fatalf("bad series span %d..%d", rep.SeriesStartedAt, rep.SeriesEndedAt)
	}
	if len(rep.Points) != 36 || len(rep.RPMPoints) != 36 || len(rep.Sessions) != 36 ||
		len(rep.TotalTPMPoints) != 36 || len(rep.NonCacheTPMPoints) != 36 || len(rep.CacheHitPoints) != 36 {
		t.Fatalf("series must have 36 points, got %d/%d/%d/%d/%d/%d",
			len(rep.Points), len(rep.RPMPoints), len(rep.Sessions),
			len(rep.TotalTPMPoints), len(rep.NonCacheTPMPoints), len(rep.CacheHitPoints))
	}
	// Latest bucket: 100/5 = 20 TPS.
	if rep.LatestTPS != 20 {
		t.Fatalf("latest_tps = %v, want 20", rep.LatestTPS)
	}
	// Window output 150 over 180s => 0.8333 TPS; legacy output TPM = 50.
	if abs(rep.AvgTPS-150.0/180.0) > 1e-9 {
		t.Fatalf("avg_tps = %v", rep.AvgTPS)
	}
	if abs(rep.TPM-50.0) > 1e-9 {
		t.Fatalf("tpm = %v, want 50", rep.TPM)
	}
	// Trailing 60s covers T-10 + T-5:
	// in=250, cw=300, cr=3450, out=150 => total=4150, non-cache=700, prompt=4000, hit=3450/4000=0.8625.
	if !rep.TotalTokensSupported || rep.LatestTotalTPM != 4150 || rep.LatestNonCacheTPM != 700 {
		t.Fatalf("latest total/non_cache TPM = %v/%v (supported=%v), want 4150/700",
			rep.LatestTotalTPM, rep.LatestNonCacheTPM, rep.TotalTokensSupported)
	}
	if abs(rep.AvgTotalTPM-4150.0/3.0) > 1e-9 || abs(rep.AvgNonCacheTPM-700.0/3.0) > 1e-9 {
		t.Fatalf("avg total/non_cache TPM = %v/%v", rep.AvgTotalTPM, rep.AvgNonCacheTPM)
	}
	if rep.LatestCacheHitRate == nil || abs(*rep.LatestCacheHitRate-3450.0/4000.0) > 1e-9 {
		t.Fatalf("latest cache hit rate = %v, want %v", rep.LatestCacheHitRate, 3450.0/4000.0)
	}
	// Trailing 60s = buckets T-60..T-5 (12 buckets): requests at T-10 and T-5 = 3.
	if rep.LatestRPM != 3 {
		t.Fatalf("latest_rpm = %v, want 3", rep.LatestRPM)
	}
	// Window requests 3 over 3 minutes => 1 RPM.
	if abs(rep.AvgRPM-1) > 1e-9 {
		t.Fatalf("avg_rpm = %v, want 1", rep.AvgRPM)
	}
	if rep.ActiveSessions != 2 {
		t.Fatalf("active_sessions = %d, want 2", rep.ActiveSessions)
	}
	if rep.State != "live" || rep.Basis != "output" {
		t.Fatalf("state/basis = %q/%q", rep.State, rep.Basis)
	}
	// The last series point is the T-5 bucket: 20 TPS, 24 RPM, rolling 60s TPM 4150 / 700.
	if rep.Points[35] != 20 || rep.RPMPoints[35] != 24 || rep.Sessions[35] != 2 ||
		rep.TotalTPMPoints[35] != 4150 || rep.NonCacheTPMPoints[35] != 700 {
		t.Fatalf("last series point %v/%v/%v/%v/%v",
			rep.Points[35], rep.RPMPoints[35], rep.Sessions[35], rep.TotalTPMPoints[35], rep.NonCacheTPMPoints[35])
	}
	// Model breakdown: claude 110 out / 2 req / 3110 total / 610 non-cache; codex 40 / 1 / 1040 / 90.
	var models map[string]proto.LiveRateBreakdown
	for _, b := range rep.Models {
		if models == nil {
			models = map[string]proto.LiveRateBreakdown{}
		}
		models[b.Name] = b
	}
	if models["claude"].Output != 110 || models["claude"].Requests != 2 ||
		models["claude"].TotalTokens != 3110 || models["claude"].NonCacheTokens != 610 {
		t.Fatalf("claude breakdown %+v", models["claude"])
	}
	if models["codex"].Output != 40 || models["codex"].Requests != 1 ||
		models["codex"].TotalTokens != 1040 || models["codex"].NonCacheTokens != 90 {
		t.Fatalf("codex breakdown %+v", models["codex"])
	}
	// Empty launcher is named "-".
	var launchers map[string]proto.LiveRateBreakdown
	for _, b := range rep.Launchers {
		if launchers == nil {
			launchers = map[string]proto.LiveRateBreakdown{}
		}
		launchers[b.Name] = b
	}
	if launchers["claude"].Output != 110 || launchers["claude"].TotalTokens != 3110 {
		t.Fatalf("claude launcher breakdown %+v", launchers["claude"])
	}
}

func TestLiveRateRolling60sTPMWindowAndLookback(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// Place an event 20 seconds BEFORE the 180s series start (T-200): it sits
	// inside the 30-minute retained ring, so the first 40 seconds (indices 0..7)
	// of the 3m rolling TPM series include it without artificial boundary drop.
	l.observe(liveNanos(now.Unix()-200), "claude", "claude", "s1", 100, 0, 900, 50, true) // total=1050, nc=150
	// Place an event at T-60 (index 24 of 36): stays in rolling 60s for indices 24..35,
	// and falls out once the 60s span advances past it.
	l.observe(liveNanos(now.Unix()-60), "claude", "claude", "s1", 200, 300, 1500, 100, true) // total=2100, nc=600

	rep := l.Snapshot(now, 180)
	// Index 0 covers [T-235 .. T-180], includes T-200.
	if rep.TotalTPMPoints[0] != 1050 || rep.NonCacheTPMPoints[0] != 150 {
		t.Fatalf("index 0 rolling TPM = %v/%v, want 1050/150", rep.TotalTPMPoints[0], rep.NonCacheTPMPoints[0])
	}
	// Index 7 (start=T-145) covers [T-200 .. T-145], still includes T-200.
	if rep.TotalTPMPoints[7] != 1050 {
		t.Fatalf("index 7 rolling TPM = %v, want 1050", rep.TotalTPMPoints[7])
	}
	// Index 8 (start=T-140) covers [T-195 .. T-140], T-200 has rolled off.
	if rep.TotalTPMPoints[8] != 0 || rep.CacheHitPoints[8] != nil {
		t.Fatalf("index 8 should be 0/nil after T-200 rolls off, got %v/%v", rep.TotalTPMPoints[8], rep.CacheHitPoints[8])
	}
	// Index 24 (start=T-60) picks up the T-60 event and holds it through index 35 (start=T-5).
	if rep.TotalTPMPoints[24] != 2100 || rep.NonCacheTPMPoints[24] != 600 {
		t.Fatalf("index 24 rolling TPM = %v/%v, want 2100/600", rep.TotalTPMPoints[24], rep.NonCacheTPMPoints[24])
	}
	if rep.TotalTPMPoints[35] != 2100 || rep.LatestTotalTPM != 2100 || rep.LatestNonCacheTPM != 600 {
		t.Fatalf("index 35 rolling TPM = %v (latest %v/%v), want 2100/600",
			rep.TotalTPMPoints[35], rep.LatestTotalTPM, rep.LatestNonCacheTPM)
	}
	// Query window (180s = 3 min) contains only the T-60 event (T-200 is outside [T-180, T-5]).
	if abs(rep.AvgTotalTPM-2100.0/3.0) > 1e-9 || abs(rep.AvgNonCacheTPM-600.0/3.0) > 1e-9 {
		t.Fatalf("window averages = %v/%v, want 700/200", rep.AvgTotalTPM, rep.AvgNonCacheTPM)
	}

	// At window=1800s, buckets older than the 30m retention horizon (even if not
	// yet pruned by drain) must not enter the first point's rolling lookback.
	l2, _ := newTestLive(t, now)
	l2.buckets[now.Unix()-proto.LiveRateRetentionSeconds-5] = &liveBucket{
		start: now.Unix() - proto.LiveRateRetentionSeconds - 5, in: 9000, cacheRead: 9000, out: 1000, req: 1,
	}
	l2.observe(liveNanos(now.Unix()-proto.LiveRateRetentionSeconds), "claude", "claude", "s1", 100, 100, 800, 50, true)
	rep30m := l2.Snapshot(now, proto.LiveRateWindowMaxSeconds)
	if rep30m.TotalTPMPoints[0] != 1050 || rep30m.NonCacheTPMPoints[0] != 250 {
		t.Fatalf("1800s Snapshot first point = %v/%v, want 1050/250", rep30m.TotalTPMPoints[0], rep30m.NonCacheTPMPoints[0])
	}
}

func TestLiveRateWindowValidation(t *testing.T) {
	cases := []struct {
		in   int
		want int
		ok   bool
	}{
		{0, 180, true},
		{180, 180, true},
		{300, 300, true}, // any 5s multiple in range
		{1800, 1800, true},
		{175, 0, false}, // off grid
		{170, 0, false}, // below min
		{1805, 0, false},
		{1801, 0, false}, // off grid above max? 1801 > max anyway
		{2000, 0, false},
	}
	for _, c := range cases {
		got, ok := liveWindow(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("liveWindow(%d) = %d,%v want %d,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestLiveRateIdleExpiry(t *testing.T) {
	now := liveBase
	l, clock := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 0, 0, 0, 10, true)

	// Within the fresh window: live.
	if rep := l.Snapshot(now.Add(10*time.Second), 180); rep.State != "live" {
		t.Fatalf("expected live after 10s, got %q", rep.State)
	}
	// Past the 15s freshness threshold: idle.
	if rep := l.Snapshot(now.Add(20*time.Second), 180); rep.State != "idle" {
		t.Fatalf("expected idle after 20s, got %q", rep.State)
	}
	// Advance beyond retention: the bucket is pruned and the ring empties.
	*clock = now.Add(31 * time.Minute)
	frame := l.drain(*clock)
	if frame != nil {
		t.Fatalf("expected no frame after retention, got %d buckets", len(frame.Buckets))
	}
	l.mu.Lock()
	if len(l.buckets) != 0 {
		l.mu.Unlock()
		t.Fatalf("buckets should be pruned, got %d", len(l.buckets))
	}
	l.mu.Unlock()
}

func TestLiveRateDrainFullThenDeltaAndSilence(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 100, 200, 300, 10, true)

	first := l.drain(now)
	if first == nil || !first.Full || !first.TotalTokens || len(first.Buckets) != 1 {
		t.Fatalf("first drain must be full with TotalTokens and 1 bucket, got %+v", first)
	}
	if first.Buckets[0].Start != now.Unix()-5 || first.Buckets[0].In != 100 ||
		first.Buckets[0].CacheWrite != 200 || first.Buckets[0].CacheRead != 300 ||
		first.Buckets[0].Out != 10 || first.Buckets[0].Req != 1 {
		t.Fatalf("bad full bucket %+v", first.Buckets[0])
	}
	// No change: silent.
	if f := l.drain(now.Add(time.Second)); f != nil {
		t.Fatalf("expected silence with no changes, got %+v", f)
	}
	// New change: delta only, not full.
	l.observe(liveNanos(now.Unix()-3), "m", "claude", "s1", 0, 50, 0, 5, false)
	second := l.drain(now.Add(2 * time.Second))
	if second == nil || second.Full || !second.TotalTokens || len(second.Buckets) != 1 {
		t.Fatalf("second drain must be one delta bucket with TotalTokens, got %+v", second)
	}
	if second.Buckets[0].In != 100 || second.Buckets[0].CacheWrite != 250 ||
		second.Buckets[0].CacheRead != 300 || second.Buckets[0].Out != 15 || second.Buckets[0].Req != 1 {
		t.Fatalf("delta bucket should carry whole value, got %+v", second.Buckets[0])
	}
}

func TestLiveRateOldRecordIgnored(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	// A record 31 minutes old is outside retention and must not create a bucket.
	l.observe(liveNanos(now.Unix()-1860), "m", "claude", "s1", 10, 20, 30, 100, true)
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("old record created %d buckets", n)
	}
}

func TestMeterLiveDedupForkAndMore(t *testing.T) {
	now := liveBase
	m := NewMeter()
	m.Live = newLiveRate()
	cutoff := now.Add(-26 * time.Hour)
	uf := &File{}

	rec := func(key string, more bool, out int64, session string, at time.Time) tokenuse.Record {
		// Build through the documented zero value: tokenuse values are core
		// records, and the domain rule forbids composite literals outside core.
		var r tokenuse.Record
		r.TimeNanos = liveNanos(at.Unix())
		r.Agent = "claude"
		r.Session = session
		r.Model = "claude-opus"
		r.Key = key
		r.More = more
		r.Tokens.Output = out
		return r
	}
	// First request counted once.
	m.Add(uf, rec("k1", false, 10, "sess", now.Add(-4*time.Second)), cutoff)
	// A fork copy with the same key in another file is dropped.
	uf2 := &File{}
	m.Add(uf2, rec("k1", false, 999, "sess", now.Add(-4*time.Second)), cutoff)
	// More chunks of the same request add output but no request.
	m.Add(uf, rec("k1", true, 5, "sess", now.Add(-3*time.Second)), cutoff)
	m.Add(uf, rec("k1", true, 7, "sess", now.Add(-2*time.Second)), cutoff)

	rep := m.Live.Snapshot(now, 180)
	if rep.LatestTPS != 22/5.0 { // 10+5+7 = 22 output in the T-5 bucket
		t.Fatalf("latest_tps = %v, want 4.4", rep.LatestTPS)
	}
	if rep.LatestRPM != 1 {
		t.Fatalf("latest_rpm = %v, want 1 request after fork/More dedupe", rep.LatestRPM)
	}
	if rep.ActiveSessions != 1 {
		t.Fatalf("active_sessions = %d, want 1", rep.ActiveSessions)
	}
	// The minute ledger agrees: one request, 22 output.
	var bucket *proto.UsageReportBucket
	for _, b := range m.Buckets {
		bucket = b
	}
	if bucket == nil || bucket.Requests != 1 || bucket.Output != 22 {
		t.Fatalf("minute ledger mismatch: %+v", bucket)
	}
}

func TestMeterLiveTimestamplessMoreAttributedToRequest(t *testing.T) {
	now := liveBase
	m := NewMeter()
	m.Live = newLiveRate()
	cutoff := now.Add(-26 * time.Hour)
	uf := &File{}

	var req tokenuse.Record
	req.TimeNanos = liveNanos(now.Unix() - 4)
	req.Agent, req.Session, req.Model, req.Key = "claude", "sess", "claude-opus", "k1"
	req.Tokens.Output = 10
	m.Add(uf, req, cutoff)

	// A later More chunk that carries no timestamp (TimeNanos == 0) must still
	// land in the request's live bucket rather than be dropped as time zero.
	var more tokenuse.Record
	more.More = true
	more.Agent, more.Session, more.Model, more.Key = "claude", "sess", "claude-opus", "k1"
	more.Tokens.Output = 7
	m.Add(uf, more, cutoff)

	frame := m.Live.drain(now)
	if frame == nil || len(frame.Buckets) != 1 {
		t.Fatalf("want one full bucket, got %+v", frame)
	}
	b := frame.Buckets[0]
	if b.Start != now.Unix()-5 || b.Out != 17 || b.Req != 1 {
		t.Fatalf("timestamp-less More lost or mis-bucketed: %+v", b)
	}
}

func TestLiveRateConcurrentRace(t *testing.T) {
	now := liveBase
	l := newLiveRate()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				l.observe(liveNanos(now.Unix()-int64(i%300)), "m", "claude", "s", int64(i), int64(i*2), int64(i*5), int64(i), i%3 == 0)
			}
		}(g)
	}
	wg.Wait()
	_ = l.Snapshot(now, 1800)
	_ = l.drain(now)
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func TestLiveRateSnapshotInvalidWindowFallsBackWithoutNaN(t *testing.T) {
	now := liveBase
	l, _ := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "claude", "claude", "s1", 10, 20, 30, 50, true)

	for _, bad := range []int{-10, 5, 60, 175, 181, 1805, 9999} {
		rep := l.Snapshot(now, bad)
		if rep.WindowSeconds != proto.LiveRateWindowDefaultSeconds {
			t.Fatalf("Snapshot(%d).WindowSeconds = %d, want default %d", bad, rep.WindowSeconds, proto.LiveRateWindowDefaultSeconds)
		}
		if math.IsNaN(rep.AvgTPS) || math.IsInf(rep.AvgTPS, 0) ||
			math.IsNaN(rep.TPM) || math.IsInf(rep.TPM, 0) ||
			math.IsNaN(rep.AvgTotalTPM) || math.IsInf(rep.AvgTotalTPM, 0) ||
			math.IsNaN(rep.AvgNonCacheTPM) || math.IsInf(rep.AvgNonCacheTPM, 0) ||
			math.IsNaN(rep.AvgRPM) || math.IsInf(rep.AvgRPM, 0) {
			t.Fatalf("Snapshot(%d) produced non-finite rate: %+v", bad, rep)
		}
		if _, err := json.Marshal(rep); err != nil {
			t.Fatalf("Snapshot(%d) failed JSON marshal: %v", bad, err)
		}
	}
}

func TestLiveRateStateEmptyEarlyClockAndBackwardStep(t *testing.T) {
	// Empty ring at early Unix epoch must be idle, not live.
	empty := newLiveRate()
	if rep := empty.Snapshot(time.Unix(5, 0), 180); rep.State != proto.LiveRateStateIdle {
		t.Fatalf("empty ring at t=5 state = %q, want idle", rep.State)
	}

	// Backward wall-clock step before lastActiveStart must report idle, not stay stuck live.
	now := liveBase
	l, _ := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 0, 0, 0, 10, true)
	if rep := l.Snapshot(now.Add(-time.Hour), 180); rep.State != proto.LiveRateStateIdle {
		t.Fatalf("backward clock step state = %q, want idle", rep.State)
	}
}

func TestAlignStartFloorsNegativeTimestamps(t *testing.T) {
	for _, tc := range []struct {
		sec  int64
		want int64
	}{
		{0, 0},
		{4, 0},
		{5, 5},
		{-1, -5},
		{-5, -5},
		{-6, -10},
	} {
		if got := alignStart(tc.sec); got != tc.want {
			t.Fatalf("alignStart(%d) = %d, want %d", tc.sec, got, tc.want)
		}
	}
}

func TestRapidLiveRateSnapshotAndAlignOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sec := rapid.Int64Range(-1000, 1000).Draw(rt, "sec")
		a := alignStart(sec)
		if a%liveBucketSeconds != 0 || a > sec || sec-a >= liveBucketSeconds {
			rt.Fatalf("alignStart(%d) = %d violates floor invariant", sec, a)
		}

		now := liveBase
		l, _ := newTestLive(t, now)
		observed := rapid.Bool().Draw(rt, "observed")
		if observed {
			l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1",
				rapid.Int64Range(0, 500).Draw(rt, "in"),
				rapid.Int64Range(0, 500).Draw(rt, "cw"),
				rapid.Int64Range(0, 5000).Draw(rt, "cr"),
				rapid.Int64Range(0, 500).Draw(rt, "out"), true)
		}
		win := rapid.IntRange(-50, 2000).Draw(rt, "win")
		deltaSec := rapid.Int64Range(-3600, 3600).Draw(rt, "deltaSec")
		snapAt := now.Add(time.Duration(deltaSec) * time.Second)
		rep := l.Snapshot(snapAt, win)

		wantWin, ok := liveWindow(win)
		if !ok {
			wantWin = proto.LiveRateWindowDefaultSeconds
		}
		if rep.WindowSeconds != wantWin {
			rt.Fatalf("WindowSeconds = %d, want %d (in=%d)", rep.WindowSeconds, wantWin, win)
		}
		if math.IsNaN(rep.AvgTPS) || math.IsInf(rep.AvgTPS, 0) ||
			math.IsNaN(rep.TPM) || math.IsInf(rep.TPM, 0) ||
			math.IsNaN(rep.AvgRPM) || math.IsInf(rep.AvgRPM, 0) {
			rt.Fatalf("non-finite rates in snapshot: %+v", rep)
		}
		wantState := proto.LiveRateStateIdle
		if observed {
			lastStart := alignStart(now.Unix() - 4)
			age := snapAt.Unix() - lastStart
			if age >= 0 && age <= proto.LiveRateStateFreshSeconds {
				wantState = proto.LiveRateStateLive
			}
		}
		if rep.State != wantState {
			rt.Fatalf("State = %q, want %q (observed=%v delta=%d)", rep.State, wantState, observed, deltaSec)
		}
	})
}

func TestLiveRateBackwardClockRecoveryAndZeroValue(t *testing.T) {
	now := liveBase
	l, clock := newTestLive(t, now)
	l.observe(liveNanos(now.Unix()-4), "m", "claude", "s1", 0, 0, 0, 10, true)

	// Clock jumps backward by 1 hour: without a new event it reports idle.
	*clock = now.Add(-time.Hour)
	if rep := l.Snapshot(*clock, 180); rep.State != proto.LiveRateStateIdle {
		t.Fatalf("before new event after backward step state = %q, want idle", rep.State)
	}
	// A fresh observation at the stepped-back time must recover State to live.
	l.observe(liveNanos(clock.Unix()-2), "m", "claude", "s1", 0, 0, 0, 15, true)
	if rep := l.Snapshot(*clock, 180); rep.State != proto.LiveRateStateLive {
		t.Fatalf("after fresh event on backward clock state = %q, want live", rep.State)
	}

	// Zero-value and nil receivers must not panic.
	var zero LiveRate
	zero.observe(liveNanos(time.Now().Unix()-2), "m", "claude", "s1", 0, 0, 0, 10, true)
	if f := zero.drain(time.Now()); f == nil || !f.Full {
		t.Fatalf("zero-value drain = %+v, want full frame", f)
	}
	if rep := zero.Snapshot(time.Now(), 180); rep.WindowSeconds != 180 {
		t.Fatalf("zero-value Snapshot window = %d, want 180", rep.WindowSeconds)
	}

	var nilLR *LiveRate
	nilLR.observe(liveNanos(now.Unix()), "m", "claude", "s1", 0, 0, 0, 10, true)
	if f := nilLR.drain(now); f != nil {
		t.Fatalf("nil drain = %+v, want nil", f)
	}
	if rep := nilLR.Snapshot(now, 180); rep.State != proto.LiveRateStateIdle || rep.WindowSeconds != 180 {
		t.Fatalf("nil Snapshot = %+v, want idle/180", rep)
	}
}

func TestLimiterWaitEdgeCases(t *testing.T) {
	var nilLim *Limiter
	if err := nilLim.Wait(context.Background(), 100); err != nil {
		t.Fatalf("nil Limiter.Wait = %v", err)
	}
	for _, rate := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		l := &Limiter{Rate: rate, Start: time.Now()}
		if err := l.Wait(context.Background(), 1024); err != nil {
			t.Fatalf("Limiter(rate=%v).Wait = %v", rate, err)
		}
	}
	l := &Limiter{Rate: 1 << 20, Start: time.Now(), Read: 50}
	if err := l.Wait(nil, -100); err != nil {
		t.Fatalf("Limiter.Wait(nil ctx, -100) = %v", err)
	}
	if l.Read != 50 {
		t.Fatalf("negative n modified Read to %d, want 50", l.Read)
	}
}

func TestRapidLiveRateBackwardClockRecovery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		jumpSec := rapid.Int64Range(60, 7200).Draw(rt, "jumpSec")
		ageSec := rapid.Int64Range(0, proto.LiveRateStateFreshSeconds).Draw(rt, "ageSec")
		now := liveBase
		l, clock := newTestLive(t, now)
		l.observe(liveNanos(now.Unix()-2), "m", "claude", "s1", 0, 0, 0, 10, true)

		*clock = now.Add(-time.Duration(jumpSec) * time.Second)
		if rep := l.Snapshot(*clock, 180); rep.State != proto.LiveRateStateIdle {
			rt.Fatalf("before recovery expected idle, got %q", rep.State)
		}
		l.observe(liveNanos(clock.Unix()-ageSec), "m", "claude", "s1", 0, 0, 0, 20, true)
		snapAt := *clock
		want := proto.LiveRateStateIdle
		if snapAt.Unix()-alignStart(clock.Unix()-ageSec) <= proto.LiveRateStateFreshSeconds {
			want = proto.LiveRateStateLive
		}
		if rep := l.Snapshot(snapAt, 180); rep.State != want {
			rt.Fatalf("after backward-clock observe state = %q, want %q (jump=%d age=%d)", rep.State, want, jumpSec, ageSec)
		}
	})
}
