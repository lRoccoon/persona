package devices

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

var liveTestBase = time.Unix(1_800_000_000, 0) // five-second aligned

func liveSnap() map[string]liveRateMachine {
	now := liveTestBase.Unix()
	latest := now - 5
	bucket := func(start int64, out int64, req int, sessions int, scopes ...proto.LiveRateScope) proto.LiveRateBucket {
		return proto.LiveRateBucket{Start: start, Out: out, Req: req, Sessions: sessions, Scopes: scopes}
	}
	a := map[int64]proto.LiveRateBucket{
		latest: bucket(latest, 100, 2, 2,
			proto.LiveRateScope{Model: "claude", Launcher: "claude", Out: 60, Req: 1},
			proto.LiveRateScope{Model: "codex", Launcher: "codex", Out: 40, Req: 1}),
		now - 10: bucket(now-10, 50, 1, 1,
			proto.LiveRateScope{Model: "claude", Launcher: "claude", Out: 50, Req: 1}),
	}
	b := map[int64]proto.LiveRateBucket{
		latest: bucket(latest, 20, 1, 1,
			proto.LiveRateScope{Model: "claude", Launcher: "claude", Out: 20, Req: 1}),
	}
	return map[string]liveRateMachine{
		"a": {buckets: a, supported: true, lastSeen: liveTestBase},
		"b": {buckets: b, supported: true, lastSeen: liveTestBase},
	}
}

func TestBuildLiveRateReportFleetAggregation(t *testing.T) {
	views := []liveMachineView{{ID: "a", Name: "A", Online: true}, {ID: "b", Name: "B", Online: false}}
	rep := buildLiveRateReport(views, liveSnap(), liveRateFilter{}, 180, liveTestBase)

	if rep.BucketSeconds != 5 || len(rep.Points) != 36 || len(rep.RPMPoints) != 36 || len(rep.Sessions) != 36 {
		t.Fatalf("bad series shape: %+v", rep)
	}
	if rep.SeriesStartedAt != liveTestBase.Unix()-180 || rep.SeriesEndedAt != liveTestBase.Unix() {
		t.Fatalf("bad span %d..%d", rep.SeriesStartedAt, rep.SeriesEndedAt)
	}
	if rep.State != "live" || rep.Basis != "output" {
		t.Fatalf("state/basis %q/%q", rep.State, rep.Basis)
	}
	// Latest complete bucket sums a (100) + b (20) = 120 => 24 TPS. The trailing
	// 60s RPM window covers both activity buckets: 2+1 (latest) + 1 (now-10) = 4.
	if rep.LatestTPS != 24 || rep.LatestRPM != 4 || rep.ActiveSessions != 3 {
		t.Fatalf("latest tps/rpm/sessions = %v/%v/%d", rep.LatestTPS, rep.LatestRPM, rep.ActiveSessions)
	}
	// Window output 170 over 180s; requests 4 over 3 min => 4/3 RPM.
	if approx(rep.AvgTPS, 170.0/180) != 0 || approx(rep.TPM, 170.0/3) != 0 {
		t.Fatalf("avg/tpm = %v/%v", rep.AvgTPS, rep.TPM)
	}
	if approx(rep.AvgRPM, 4.0/3) != 0 {
		t.Fatalf("avg_rpm = %v want 4/3", rep.AvgRPM)
	}
	if len(rep.Machines) != 2 || rep.Machines[0].MachineID != "a" || rep.Machines[1].MachineID != "b" {
		t.Fatalf("machines not sorted: %+v", rep.Machines)
	}
	if !rep.Machines[0].Online || rep.Machines[1].Online {
		t.Fatalf("online flags wrong: %+v %+v", rep.Machines[0], rep.Machines[1])
	}
	if rep.Machines[0].Output != 150 || rep.Machines[0].Requests != 3 {
		t.Fatalf("machine a totals %+v", rep.Machines[0])
	}
	models := map[string]proto.LiveRateBreakdown{}
	for _, m := range rep.Models {
		models[m.Name] = m
	}
	if models["claude"].Output != 130 || models["claude"].Requests != 3 {
		t.Fatalf("claude facet %+v", models["claude"])
	}
	if models["codex"].Output != 40 || models["codex"].Requests != 1 {
		t.Fatalf("codex facet %+v", models["codex"])
	}
}

func TestBuildLiveRateReportFilters(t *testing.T) {
	views := []liveMachineView{{ID: "a"}, {ID: "b"}}
	snap := liveSnap()

	codex := buildLiveRateReport(views, snap, liveRateFilter{model: "codex"}, 180, liveTestBase)
	if codex.LatestTPS != 8 || codex.LatestRPM != 1 { // 40/5, 1 req at latest
		t.Fatalf("codex filter latest %v/%v", codex.LatestTPS, codex.LatestRPM)
	}
	if len(codex.Models) != 1 || codex.Models[0].Name != "codex" {
		t.Fatalf("models facet should narrow to codex: %+v", codex.Models)
	}
	if codex.Machines[0].Output != 40 {
		t.Fatalf("machine a codex output %d", codex.Machines[0].Output)
	}
	// Sessions are bucket-level presence, not attributed to a scope, so the model
	// filter leaves the selected machines' active-session count intact.
	if codex.Machines[0].ActiveSessions != 2 || codex.ActiveSessions != 3 {
		t.Fatalf("session presence should stay bucket-total under a model filter: machine=%d fleet=%d",
			codex.Machines[0].ActiveSessions, codex.ActiveSessions)
	}

	// Combined model+launcher intersection: claude/claude across a and b = 130.
	both := buildLiveRateReport(views, snap, liveRateFilter{model: "claude", launcher: "claude"}, 180, liveTestBase)
	if both.AvgTPS <= 0 || both.Machines[0].Output != 110 || both.Machines[1].Output != 20 {
		t.Fatalf("combined filter totals a=%d b=%d", both.Machines[0].Output, both.Machines[1].Output)
	}

	// Unknown launcher sentinel.
	latestBucket := snap["a"].buckets[liveTestBase.Unix()-5]
	latestBucket.Scopes = append(latestBucket.Scopes,
		proto.LiveRateScope{Model: "m", Launcher: "-", Out: 7, Req: 1})
	snap["a"].buckets[liveTestBase.Unix()-5] = latestBucket
	unknown := buildLiveRateReport(views, snap, liveRateFilter{launcher: "-"}, 180, liveTestBase)
	if unknown.Machines[0].Output != 7 || unknown.Machines[0].Requests != 1 {
		t.Fatalf("unknown launcher filter %+v", unknown.Machines[0])
	}
}

func TestLiveRateIdleAndUnsupported(t *testing.T) {
	// A machine that never sent a frame is unsupported/idle and contributes zeros.
	oldViews := []liveMachineView{{ID: "old", Online: true}}
	rep := buildLiveRateReport(oldViews, map[string]liveRateMachine{}, liveRateFilter{}, 180, liveTestBase)
	if rep.State != "idle" || rep.LatestTPS != 0 || rep.ActiveSessions != 0 {
		t.Fatalf("empty fleet %+v", rep)
	}
	if len(rep.Machines) != 1 || rep.Machines[0].Supported || rep.Machines[0].State != "idle" {
		t.Fatalf("old node should be unsupported/idle: %+v", rep.Machines[0])
	}
	if rep.Machines[0].LastSeenAt != 0 {
		t.Fatalf("never-seen machine must omit last_seen_at, got %d", rep.Machines[0].LastSeenAt)
	}

	// A frame older than the freshness window is idle but still in the series.
	staleViews := []liveMachineView{{ID: "a", Online: true}}
	stale := liveSnap()
	stale["a"] = liveRateMachine{supported: true, lastSeen: liveTestBase.Add(-2 * time.Minute),
		buckets: map[int64]proto.LiveRateBucket{liveTestBase.Unix() - 120: {Start: liveTestBase.Unix() - 120, Out: 10, Req: 1}}}
	rep = buildLiveRateReport(staleViews, stale, liveRateFilter{}, 180, liveTestBase)
	if rep.State != "idle" {
		t.Fatalf("stale machine should be idle: %q", rep.State)
	}
	if rep.Machines[0].State != "idle" {
		t.Fatalf("stale machine row state = %q", rep.Machines[0].State)
	}
}

func TestParseLiveWindow(t *testing.T) {
	cases := map[string]int{
		"": 180, "180s": 180, "3m": 180, "600s": 600, "10m": 600,
		"1800s": 1800, "30m": 1800, "300": 300, "12m": 720,
	}
	for in, want := range cases {
		got, err := parseLiveWindow(in)
		if err != nil || got != want {
			t.Fatalf("parseLiveWindow(%q) = %d,%v want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"175s", "2m", "1801s", "abc", "0s", "100s"} {
		if _, err := parseLiveWindow(in); err == nil {
			t.Fatalf("expected error for %q", in)
		}
	}
}

func TestLiveRateBookApplyFullDeltaForget(t *testing.T) {
	b := newLiveRateBook()
	now := time.Now()
	b.apply("a", proto.LiveRateFrame{Full: true, Buckets: []proto.LiveRateBucket{
		{Start: now.Unix() - 5, Out: 10, Req: 1}, {Start: now.Unix() - 10, Out: 5, Req: 1}}}, now)
	snap := b.snapshot()
	if len(snap["a"].buckets) != 2 || !snap["a"].supported {
		t.Fatalf("full apply %+v", snap["a"])
	}
	// Delta replaces one bucket's whole value and adds a new one.
	b.apply("a", proto.LiveRateFrame{Buckets: []proto.LiveRateBucket{{Start: now.Unix() - 5, Out: 99, Req: 3}}}, now)
	snap = b.snapshot()
	if snap["a"].buckets[now.Unix()-5].Out != 99 || snap["a"].buckets[now.Unix()-5].Req != 3 {
		t.Fatalf("delta upsert %+v", snap["a"].buckets[now.Unix()-5])
	}
	if len(snap["a"].buckets) != 2 {
		t.Fatalf("delta must not drop untouched buckets, got %d", len(snap["a"].buckets))
	}
	b.forget("a")
	if len(b.snapshot()) != 0 {
		t.Fatal("forget should drop the machine")
	}
}

func TestLiveRateRoute(t *testing.T) {
	d := newTestDevices(t)
	entry, _ := json.Marshal(MachineConfig{ID: "a", Name: "A", Kind: kindLink})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{entry}})
	now := time.Now()
	latest := alignLiveStart(now.Unix()) - 5
	frame := proto.LiveRateFrame{Full: true, Buckets: []proto.LiveRateBucket{{
		Start: latest, Out: 100, Req: 2, Sessions: 1,
		Scopes: []proto.LiveRateScope{{Model: "opus", Launcher: "claude", Out: 100, Req: 2}},
	}}}
	raw, _ := json.Marshal(frame)
	d.onLiveRate("a", raw, now)

	mux := http.NewServeMux()
	d.liveRateRoutes(mux)
	get := func(target string) (int, proto.LiveRateReport) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		var rep proto.LiveRateReport
		_ = json.Unmarshal(rec.Body.Bytes(), &rep)
		return rec.Code, rep
	}

	code, rep := get("/api/v1/machines/live-rate")
	if code != 200 || rep.BucketSeconds != 5 || len(rep.Points) != 36 {
		t.Fatalf("default route %d %+v", code, rep)
	}
	if len(rep.Machines) != 1 || !rep.Machines[0].Supported || rep.Machines[0].Output != 100 || rep.Machines[0].Requests != 2 {
		t.Fatalf("machine breakdown %+v", rep.Machines)
	}
	if len(rep.Models) != 1 || rep.Models[0].Name != "opus" {
		t.Fatalf("models %+v", rep.Models)
	}

	if code, rep = get("/api/v1/machines/live-rate?window=10m"); code != 200 || len(rep.Points) != 120 {
		t.Fatalf("10m window %d points=%d", code, len(rep.Points))
	}
	if code, _ = get("/api/v1/machines/live-rate?window=bogus"); code != http.StatusBadRequest {
		t.Fatalf("bad window code=%d", code)
	}
	if code, _ = get("/api/v1/machines/live-rate?machine=ghost"); code != http.StatusNotFound {
		t.Fatalf("unknown machine code=%d", code)
	}
	if code, rep = get("/api/v1/machines/live-rate?machine=a&model=opus"); code != 200 || rep.Machines[0].Output != 100 {
		t.Fatalf("machine+model filter %d %+v", code, rep.Machines)
	}
	if code, rep = get("/api/v1/machines/live-rate?model=nope"); code != 200 || rep.Machines[0].Output != 0 {
		t.Fatalf("non-matching model should be zero, got %d %+v", code, rep.Machines[0])
	}
}

func TestLiveRateAbsorbedMachineResolvesToOwner(t *testing.T) {
	d := newTestDevices(t)
	mk := func(id string) json.RawMessage {
		b, _ := json.Marshal(MachineConfig{ID: id, Name: id, Kind: kindLink})
		return b
	}
	d.Configure(devicewire.Config{Machines: []json.RawMessage{mk("box"), mk("link")}})
	owner, absorbed := d.cfgMachine("box"), d.cfgMachine("link")
	if owner == nil || absorbed == nil {
		t.Fatal("expected both configured machines")
	}
	// UID grouping absorbed "link" into the physical "box"; the canonical roster
	// order contains only the owner.
	d.fleet.mu.Lock()
	d.fleet.init()
	d.fleet.absorbed[absorbed] = owner
	d.fleet.order = []*Machine{owner}
	d.fleet.mu.Unlock()

	now := time.Now()
	latest := alignLiveStart(now.Unix()) - 5
	frame := proto.LiveRateFrame{Full: true, Buckets: []proto.LiveRateBucket{{
		Start: latest, Out: 100, Req: 2, Sessions: 1,
	}}}
	raw, _ := json.Marshal(frame)
	d.onLiveRate("box", raw, now) // events are keyed by the resolved owner id

	mux := http.NewServeMux()
	d.liveRateRoutes(mux)
	get := func(target string) (int, proto.LiveRateReport) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		var rep proto.LiveRateReport
		_ = json.Unmarshal(rec.Body.Bytes(), &rep)
		return rec.Code, rep
	}

	code, rep := get("/api/v1/machines/live-rate")
	if code != 200 {
		t.Fatalf("fleet code=%d", code)
	}
	if len(rep.Machines) != 1 || string(rep.Machines[0].MachineID) != "box" {
		t.Fatalf("absorbed entry must not add a row: %+v", rep.Machines)
	}

	// Querying the absorbed id resolves to the owner's ring instead of an empty one.
	code, rep = get("/api/v1/machines/live-rate?machine=link")
	if code != 200 || len(rep.Machines) != 1 || string(rep.Machines[0].MachineID) != "box" || rep.Machines[0].Output != 100 {
		t.Fatalf("absorbed machine filter must resolve to owner: code=%d %+v", code, rep.Machines)
	}
}

func approx(a, b float64) float64 {
	if a-b > 1e-9 || b-a > 1e-9 {
		return 1
	}
	return 0
}

func TestBuildLiveRateReportTotalAndNonCacheTPM(t *testing.T) {
	now := liveTestBase.Unix()
	latest := now - 5
	views := []liveMachineView{
		{ID: "a", Name: "A", Online: true},
		{ID: "b", Name: "B", Online: true},
	}
	snap := map[string]liveRateMachine{
		"a": {
			supported:            true,
			totalTokensSupported: true,
			lastSeen:             liveTestBase,
			buckets: map[int64]proto.LiveRateBucket{
				// Lookback bucket 20s before 180s series start (T-200): enters rolling 60s for index 0..7, not window average.
				now - 200: {
					Start: now - 200, In: 100, CacheWrite: 100, CacheRead: 800, Out: 50, Req: 1, Sessions: 1,
					Scopes: []proto.LiveRateScope{{Model: "claude", Launcher: "claude", In: 100, CacheWrite: 100, CacheRead: 800, Out: 50, Req: 1}},
				},
				// Inside trailing 60s of latest bucket (T-10):
				now - 10: {
					Start: now - 10, In: 200, CacheWrite: 300, CacheRead: 4500, Out: 100, Req: 1, Sessions: 1,
					Scopes: []proto.LiveRateScope{{Model: "claude", Launcher: "claude", In: 200, CacheWrite: 300, CacheRead: 4500, Out: 100, Req: 1}},
				},
				// Latest bucket (T-5):
				latest: {
					Start: latest, In: 500, CacheWrite: 500, CacheRead: 9000, Out: 200, Req: 2, Sessions: 2,
					Scopes: []proto.LiveRateScope{
						{Model: "claude", Launcher: "claude", In: 400, CacheWrite: 400, CacheRead: 8200, Out: 120, Req: 1},
						{Model: "codex", Launcher: "codex", In: 100, CacheWrite: 100, CacheRead: 800, Out: 80, Req: 1},
					},
				},
			},
		},
		"b": {
			supported:            true,
			totalTokensSupported: true,
			lastSeen:             liveTestBase,
			buckets: map[int64]proto.LiveRateBucket{
				latest: {
					Start: latest, In: 100, CacheWrite: 0, CacheRead: 900, Out: 50, Req: 1, Sessions: 1,
					Scopes: []proto.LiveRateScope{{Model: "claude", Launcher: "claude", In: 100, CacheWrite: 0, CacheRead: 900, Out: 50, Req: 1}},
				},
			},
		},
	}

	rep := buildLiveRateReport(views, snap, liveRateFilter{}, 180, liveTestBase)
	if !rep.TotalTokensSupported {
		t.Fatal("expected TotalTokensSupported = true")
	}
	if len(rep.TotalTPMPoints) != 36 || len(rep.NonCacheTPMPoints) != 36 || len(rep.CacheHitPoints) != 36 {
		t.Fatalf("bad TPM series lengths: %d/%d/%d", len(rep.TotalTPMPoints), len(rep.NonCacheTPMPoints), len(rep.CacheHitPoints))
	}
	// Index 0 includes T-200 lookback from machine a: total=1050, non_cache=250, hit=800/1000=0.8.
	if rep.TotalTPMPoints[0] != 1050 || rep.NonCacheTPMPoints[0] != 250 {
		t.Fatalf("index 0 rolling TPM = %v/%v, want 1050/250", rep.TotalTPMPoints[0], rep.NonCacheTPMPoints[0])
	}
	if rep.CacheHitPoints[0] == nil || approx(*rep.CacheHitPoints[0], 0.8) != 0 {
		t.Fatalf("index 0 cache hit = %v, want 0.8", rep.CacheHitPoints[0])
	}
	// Index 8 has no rolling tokens -> hit rate nil (not 0).
	if rep.TotalTPMPoints[8] != 0 || rep.CacheHitPoints[8] != nil {
		t.Fatalf("index 8 should be 0/nil, got %v/%v", rep.TotalTPMPoints[8], rep.CacheHitPoints[8])
	}
	// Latest (trailing 60s):
	// a: T-10 (in=200,cw=300,cr=4500,out=100 => tot=5100,nc=600) + T-5 (in=500,cw=500,cr=9000,out=200 => tot=10200,nc=1200)
	//    => a tot=15300, nc=1800
	// b: T-5 (in=100,cw=0,cr=900,out=50 => tot=1050,nc=150)
	// Fleet latest: tot=16350, nc=1950, prompt=800+800+14400=16000, cr=14400 => hit=14400/16000=0.9.
	if rep.LatestTotalTPM != 16350 || rep.LatestNonCacheTPM != 1950 {
		t.Fatalf("fleet latest TPM = %v/%v, want 16350/1950", rep.LatestTotalTPM, rep.LatestNonCacheTPM)
	}
	if rep.LatestCacheHitRate == nil || approx(*rep.LatestCacheHitRate, 0.9) != 0 {
		t.Fatalf("fleet latest cache hit = %v, want 0.9", rep.LatestCacheHitRate)
	}
	// Legacy output TPM is preserved: window output = 100+200+50 = 350 over 3 min.
	if approx(rep.TPM, 350.0/3.0) != 0 {
		t.Fatalf("legacy output TPM changed: %v", rep.TPM)
	}
	// Window averages (3 min): fleetTotal=16350, fleetNonCache=1950.
	if approx(rep.AvgTotalTPM, 16350.0/3.0) != 0 || approx(rep.AvgNonCacheTPM, 1950.0/3.0) != 0 {
		t.Fatalf("fleet avg TPM = %v/%v", rep.AvgTotalTPM, rep.AvgNonCacheTPM)
	}
	// Per-machine breakdown.
	if !rep.Machines[0].TotalTokensSupported || rep.Machines[0].LatestTotalTPM != 15300 || rep.Machines[0].LatestNonCacheTPM != 1800 {
		t.Fatalf("machine a TPM = %+v", rep.Machines[0])
	}
	if !rep.Machines[1].TotalTokensSupported || rep.Machines[1].LatestTotalTPM != 1050 || rep.Machines[1].LatestNonCacheTPM != 150 {
		t.Fatalf("machine b TPM = %+v", rep.Machines[1])
	}
	// Model filter narrows rolling TPM and hit rate to codex only (in=100,cw=100,cr=800,out=80 => tot=1080,nc=280,hit=0.8).
	codex := buildLiveRateReport(views, snap, liveRateFilter{model: "codex"}, 180, liveTestBase)
	if codex.LatestTotalTPM != 1080 || codex.LatestNonCacheTPM != 280 {
		t.Fatalf("codex filtered TPM = %v/%v, want 1080/280", codex.LatestTotalTPM, codex.LatestNonCacheTPM)
	}
	if codex.LatestCacheHitRate == nil || approx(*codex.LatestCacheHitRate, 0.8) != 0 {
		t.Fatalf("codex filtered cache hit = %v, want 0.8", codex.LatestCacheHitRate)
	}
}

func TestBuildLiveRateReportLegacyNodeDegradationAndMixedFleet(t *testing.T) {
	now := liveTestBase.Unix()
	latest := now - 5

	// 1. All-legacy fleet: TotalTokensSupported is false and TPM series are omitted.
	legacyViews := []liveMachineView{{ID: "old", Name: "Old", Online: true}}
	legacySnap := map[string]liveRateMachine{
		"old": {
			supported:            true,
			totalTokensSupported: false,
			lastSeen:             liveTestBase,
			buckets: map[int64]proto.LiveRateBucket{
				latest: {Start: latest, Out: 100, Req: 2, Sessions: 1,
					Scopes: []proto.LiveRateScope{{Model: "claude", Launcher: "claude", Out: 100, Req: 2}}},
			},
		},
	}
	legacyRep := buildLiveRateReport(legacyViews, legacySnap, liveRateFilter{}, 180, liveTestBase)
	if legacyRep.TotalTokensSupported || legacyRep.TotalTPMPoints != nil || legacyRep.NonCacheTPMPoints != nil || legacyRep.CacheHitPoints != nil {
		t.Fatalf("all-legacy fleet must omit total TPM fields: %+v", legacyRep)
	}
	if legacyRep.LatestTPS != 20 || legacyRep.Machines[0].TotalTokensSupported {
		t.Fatalf("legacy machine TPS or flag wrong: %+v", legacyRep.Machines[0])
	}

	// 2. Mixed fleet (one new node + one legacy node): legacy node still counts
	// toward TPS/RPM but does not pollute total/non-cache TPM or model TPM.
	mixedViews := []liveMachineView{
		{ID: "new", Name: "New", Online: true},
		{ID: "old", Name: "Old", Online: true},
	}
	mixedSnap := map[string]liveRateMachine{
		"new": {
			supported:            true,
			totalTokensSupported: true,
			lastSeen:             liveTestBase,
			buckets: map[int64]proto.LiveRateBucket{
				latest: {Start: latest, In: 100, CacheWrite: 100, CacheRead: 800, Out: 50, Req: 1, Sessions: 1,
					Scopes: []proto.LiveRateScope{{Model: "claude", Launcher: "claude", In: 100, CacheWrite: 100, CacheRead: 800, Out: 50, Req: 1}}},
			},
		},
		"old": legacySnap["old"],
	}
	mixedRep := buildLiveRateReport(mixedViews, mixedSnap, liveRateFilter{}, 180, liveTestBase)
	if !mixedRep.TotalTokensSupported {
		t.Fatal("mixed fleet should report TotalTokensSupported = true")
	}
	// TPS sums both nodes: (50 + 100) / 5 = 30.
	if mixedRep.LatestTPS != 30 {
		t.Fatalf("mixed LatestTPS = %v, want 30", mixedRep.LatestTPS)
	}
	// Total TPM comes only from "new" (1050 total, 250 non-cache, hit 0.8), never polluted by "old"'s 100 output.
	if mixedRep.LatestTotalTPM != 1050 || mixedRep.LatestNonCacheTPM != 250 {
		t.Fatalf("mixed fleet TPM polluted by legacy node: %v/%v", mixedRep.LatestTotalTPM, mixedRep.LatestNonCacheTPM)
	}
	if mixedRep.LatestCacheHitRate == nil || approx(*mixedRep.LatestCacheHitRate, 0.8) != 0 {
		t.Fatalf("mixed fleet hit rate = %v, want 0.8", mixedRep.LatestCacheHitRate)
	}
	if !mixedRep.Machines[0].TotalTokensSupported || mixedRep.Machines[1].TotalTokensSupported {
		t.Fatalf("mixed machine flags wrong: %+v %+v", mixedRep.Machines[0], mixedRep.Machines[1])
	}
	if mixedRep.Machines[1].LatestTotalTPM != 0 || mixedRep.Machines[1].TotalTokens != 0 {
		t.Fatalf("legacy machine must keep zero TPM: %+v", mixedRep.Machines[1])
	}
	if len(mixedRep.Models) != 1 || !mixedRep.Models[0].TotalTokensSupported || mixedRep.Models[0].Output != 150 || mixedRep.Models[0].TotalTokens != 1050 || mixedRep.Models[0].NonCacheTokens != 250 {
		t.Fatalf("mixed model breakdown wrong: %+v", mixedRep.Models)
	}

	// A model reported ONLY by the legacy node keeps its TPS/RPM row but marks
	// TotalTokensSupported=false so clients do not misrender missing TPM as 0/0.
	mixedSnap["old"].buckets[latest] = proto.LiveRateBucket{
		Start: latest, Out: 100, Req: 2, Sessions: 1,
		Scopes: []proto.LiveRateScope{
			{Model: "claude", Launcher: "claude", Out: 60, Req: 1},
			{Model: "legacy-only", Launcher: "legacy", Out: 40, Req: 1},
		},
	}
	mixedRep2 := buildLiveRateReport(mixedViews, mixedSnap, liveRateFilter{}, 180, liveTestBase)
	byModel := map[string]proto.LiveRateBreakdown{}
	for _, m := range mixedRep2.Models {
		byModel[m.Name] = m
	}
	if !byModel["claude"].TotalTokensSupported || byModel["claude"].TotalTokens != 1050 {
		t.Fatalf("claude breakdown wrong: %+v", byModel["claude"])
	}
	if byModel["legacy-only"].TotalTokensSupported || byModel["legacy-only"].TotalTokens != 0 || byModel["legacy-only"].Output != 40 {
		t.Fatalf("legacy-only model must have TotalTokensSupported=false: %+v", byModel["legacy-only"])
	}
}

func TestLiveRateBookApplyCapabilityFlipOnDroppedFullFrame(t *testing.T) {
	b := newLiveRateBook()
	now := liveTestBase
	t1 := now.Unix() - 10
	t2 := now.Unix() - 5

	// 1. Downgrade reconnect whose Full frame was dropped: a subsequent legacy
	// delta frame (Full=false, TotalTokens=false) must clear the ring and flip
	// totalTokensSupported to false so legacy deltas are not treated as TPM.
	b.apply("a", proto.LiveRateFrame{Full: true, TotalTokens: true, Buckets: []proto.LiveRateBucket{
		{Start: t1, In: 100, CacheRead: 900, Out: 50, Req: 1},
	}}, now)
	if !b.snapshot()["a"].totalTokensSupported {
		t.Fatal("expected totalTokensSupported after new full frame")
	}
	b.apply("a", proto.LiveRateFrame{Full: false, TotalTokens: false, Buckets: []proto.LiveRateBucket{
		{Start: t2, Out: 20, Req: 1},
	}}, now)
	snap := b.snapshot()["a"]
	if snap.totalTokensSupported {
		t.Fatal("downgrade delta without Full must flip totalTokensSupported to false")
	}
	if _, hasOld := snap.buckets[t1]; hasOld {
		t.Fatal("downgrade delta must drop incompatible pre-flip buckets")
	}
	if snap.buckets[t2].Out != 20 {
		t.Fatalf("expected post-flip bucket kept, got %+v", snap.buckets[t2])
	}

	// 2. Upgrade reconnect whose Full frame was dropped: a subsequent upgraded
	// delta frame (Full=false, TotalTokens=true) must clear legacy output-only
	// buckets so they do not mix into full-token TPM.
	b.apply("a", proto.LiveRateFrame{Full: false, TotalTokens: true, Buckets: []proto.LiveRateBucket{
		{Start: t1, In: 300, CacheWrite: 100, CacheRead: 600, Out: 40, Req: 1},
	}}, now)
	snap = b.snapshot()["a"]
	if !snap.totalTokensSupported {
		t.Fatal("upgrade delta without Full must flip totalTokensSupported to true")
	}
	if _, hasLegacy := snap.buckets[t2]; hasLegacy {
		t.Fatal("upgrade delta must drop incompatible legacy buckets")
	}
	if snap.buckets[t1].In != 300 || snap.buckets[t1].CacheRead != 600 {
		t.Fatalf("expected upgraded bucket kept, got %+v", snap.buckets[t1])
	}
}

func TestBuildLiveRateReportWindow1800ClampsRetentionLookback(t *testing.T) {
	now := liveTestBase
	nowSec := now.Unix()
	views := []liveMachineView{{ID: "quiet", Name: "Quiet", Online: true}, {ID: "active", Name: "Active", Online: true}}

	// Bucket older than the 1800s retention cutoff (nowSec - 1805): still in the
	// quiet machine's map because no newer frame triggered apply()'s prune, while
	// already pruned from the active machine. Both must produce identical 1800s
	// first-point rolling TPM (clamped at the retention horizon).
	expiredStart := nowSec - proto.LiveRateRetentionSeconds - 5
	firstStart := nowSec - proto.LiveRateRetentionSeconds
	bFirst := proto.LiveRateBucket{Start: firstStart, In: 100, CacheWrite: 100, CacheRead: 800, Out: 50, Req: 1}
	bExpired := proto.LiveRateBucket{Start: expiredStart, In: 5000, CacheWrite: 0, CacheRead: 5000, Out: 500, Req: 1}

	snap := map[string]liveRateMachine{
		"quiet":  {supported: true, totalTokensSupported: true, lastSeen: now, buckets: map[int64]proto.LiveRateBucket{expiredStart: bExpired, firstStart: bFirst}},
		"active": {supported: true, totalTokensSupported: true, lastSeen: now, buckets: map[int64]proto.LiveRateBucket{firstStart: bFirst}},
	}
	repQuiet := buildLiveRateReport(views[:1], snap, liveRateFilter{}, proto.LiveRateWindowMaxSeconds, now)
	repActive := buildLiveRateReport(views[1:], snap, liveRateFilter{}, proto.LiveRateWindowMaxSeconds, now)

	if repQuiet.TotalTPMPoints[0] != 1050 || repActive.TotalTPMPoints[0] != 1050 {
		t.Fatalf("1800s first point mismatch: quiet=%v active=%v, want 1050", repQuiet.TotalTPMPoints[0], repActive.TotalTPMPoints[0])
	}
	if repQuiet.NonCacheTPMPoints[0] != 250 || repActive.NonCacheTPMPoints[0] != 250 {
		t.Fatalf("1800s first non-cache mismatch: quiet=%v active=%v, want 250", repQuiet.NonCacheTPMPoints[0], repActive.NonCacheTPMPoints[0])
	}
}
