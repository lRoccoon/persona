//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type throughputUsageSample struct {
	At         time.Time
	Machine    string
	Agent      string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// selfCheckThroughputTestStore simulates Postgres UsageSpans (width_bucket semantics),
// WorkEventsBetween, NorthStarCards, and ConfirmationCounts in memory while counting query calls.
type selfCheckThroughputTestStore struct {
	*selfCheckTestStore
	usageRows       []throughputUsageSample
	usageMachineErr error
	usageAgentErr   error
	workEvents      []db.WorkEvent
	workEventsErr   error

	usageCalls      atomic.Int32
	workEventCalls  atomic.Int32
	northStarCalls  atomic.Int32
	lastUsageBounds []time.Time
}

func (s *selfCheckThroughputTestStore) NorthStarCards(ctx context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	s.northStarCalls.Add(1)
	return s.selfCheckTestStore.NorthStarCards(ctx, since, until)
}

func (s *selfCheckThroughputTestStore) UsageSpans(_ context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error) {
	s.usageCalls.Add(1)
	if by == db.UsageByMachine {
		s.lastUsageBounds = slices.Clone(bounds)
	}
	if by == db.UsageByMachine && s.usageMachineErr != nil {
		return nil, s.usageMachineErr
	}
	if by == db.UsageByAgent && s.usageAgentErr != nil {
		return nil, s.usageAgentErr
	}
	if len(bounds) < 2 {
		return nil, nil
	}
	type key struct {
		span    int
		machine string
		agent   string
	}
	agg := map[key]*db.UsageSpan{}
	start, end := bounds[0], bounds[len(bounds)-1]
	for _, r := range s.usageRows {
		if r.At.Before(start) || !r.At.Before(end) {
			continue
		}
		// Match Postgres width_bucket(ts, bounds) - 1 over strictly increasing bounds.
		idx := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(r.At) }) - 1
		if idx < 0 || idx >= len(bounds)-1 {
			continue
		}
		k := key{span: idx}
		switch by {
		case db.UsageByMachine:
			k.machine = r.Machine
		case db.UsageByAgent:
			k.agent = r.Agent
		}
		sp := agg[k]
		if sp == nil {
			sp = &db.UsageSpan{Span: idx, Machine: k.machine, Agent: k.agent}
			agg[k] = sp
		}
		sp.Input += r.Input
		sp.CacheWrite += r.CacheWrite
		sp.CacheRead += r.CacheRead
		sp.Output += r.Output
		sp.Requests += r.Requests
	}
	out := make([]db.UsageSpan, 0, len(agg))
	for _, sp := range agg {
		out = append(out, *sp)
	}
	slices.SortFunc(out, func(a, b db.UsageSpan) int {
		return cmp.Or(cmp.Compare(a.Span, b.Span), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Agent, b.Agent))
	})
	return out, nil
}

func (s *selfCheckThroughputTestStore) WorkEventsBetween(_ context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error) {
	s.workEventCalls.Add(1)
	if s.workEventsErr != nil {
		return nil, s.workEventsErr
	}
	out := []db.WorkEvent{}
	for _, e := range s.workEvents {
		if e.At.Before(since) || e.At.After(until) {
			continue
		}
		if len(kinds) > 0 && !slices.Contains(kinds, e.Kind) {
			continue
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	return out, nil
}

type selfCheckThroughputDevices struct {
	*fakeDevices
	machines []devices.Summary
	sessions map[string][]proto.Session
	shown    map[string]devices.Shown
}

func (d *selfCheckThroughputDevices) List() []devices.Summary {
	return d.machines
}

func (d *selfCheckThroughputDevices) Summary(id string) (devices.Summary, bool) {
	for _, m := range d.machines {
		if m.ID == id {
			return m, true
		}
	}
	return devices.Summary{}, false
}

func (d *selfCheckThroughputDevices) Shown(id string) (devices.Shown, bool) {
	if sh, ok := d.shown[id]; ok {
		return sh, true
	}
	if _, ok := d.Summary(id); ok {
		return devices.Shown{Listed: true}, true
	}
	return devices.Shown{}, false
}

func (d *selfCheckThroughputDevices) Sessions(id string) ([]proto.Session, bool) {
	list, ok := d.sessions[id]
	if !ok {
		return nil, false
	}
	return slices.Clone(list), true
}

func (d *selfCheckThroughputDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.sessions[id]
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

type selfCheckHiddenDirs struct {
	rules map[string][]proto.HiddenAgentDir
	homes map[string]string
}

func (h *selfCheckHiddenDirs) HiddenAgentDirs(_ context.Context, id string) ([]proto.HiddenAgentDir, string, error) {
	return h.rules[id], h.homes[id], nil
}

func (h *selfCheckHiddenDirs) EditHiddenAgentDirs(_ context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	next, err := edit(h.rules[id])
	if err != nil {
		return nil, err
	}
	if h.rules == nil {
		h.rules = map[string][]proto.HiddenAgentDir{}
	}
	h.rules[id] = next
	return next, nil
}

func approxEqual(a, b, eps float64) bool {
	return math.Abs(a-b) <= eps
}

func TestSelfCheckThroughputTokenAggregationSortingAndTopLimit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)

	var rows []throughputUsageSample
	var wantTotal24h, wantTotal7d int64
	var wantTurns24h, wantTurns7d int64

	// 20 machines (> Top 16 cap), with deliberate tie on 7d tokens between node-02 and node-03
	// broken by 24h tokens desc, and tie on both 7d & 24h between node-04 and node-05 broken by ID asc.
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("node-%02d", i)
		tok7dOnly := int64((21 - i) * 1000)
		tok24h := int64((21 - i) * 100)
		switch i {
		case 2:
			tok7dOnly, tok24h = 15000, 4000 // 7d=19000, 24h=4000
		case 3:
			tok7dOnly, tok24h = 16000, 3000 // 7d=19000, 24h=3000 (loses to node-02 on 24h)
		case 4:
			tok7dOnly, tok24h = 15000, 2000 // 7d=17000, 24h=2000 (beats node-05 by ID asc)
		case 5:
			tok7dOnly, tok24h = 15000, 2000 // 7d=17000, 24h=2000
		}
		agent := fmt.Sprintf("engine-%02d", i)
		switch i {
		case 1:
			agent = "Claude" // case-normalized to "claude"
		case 20:
			agent = "  " // blank normalized to "unknown"
		}
		// Inside [until-7d, until-24h)
		rows = append(rows, throughputUsageSample{
			At: now.Add(-48 * time.Hour), Machine: id, Agent: agent,
			Input: tok7dOnly / 2, Output: tok7dOnly - tok7dOnly/2, Requests: 10,
		})
		// Inside [until-24h, until)
		rows = append(rows, throughputUsageSample{
			At: now.Add(-2 * time.Hour), Machine: id, Agent: agent,
			CacheRead: tok24h, Requests: 5,
		})
		wantTotal7d += tok7dOnly + tok24h
		wantTotal24h += tok24h
		wantTurns7d += 15
		wantTurns24h += 5
	}
	// Rows strictly outside [until-7d, until) MUST be excluded.
	rows = append(rows,
		throughputUsageSample{At: now.Add(-7*24*time.Hour - time.Minute), Machine: "node-old", Agent: "claude", Input: 999999, Requests: 99},
		throughputUsageSample{At: now, Machine: "node-exact-until", Agent: "claude", Input: 888888, Requests: 88},
	)

	st := &selfCheckThroughputTestStore{
		selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
		usageRows:          rows,
	}
	devs := &selfCheckThroughputDevices{
		fakeDevices: &fakeDevices{},
		machines: []devices.Summary{
			{ID: "node-01", Name: "Primary Box", Online: true, Reachable: true},
			{ID: "node-02", Name: "Runner Alpha", Online: true, Reachable: true},
		},
	}
	f := newFakeHub().withMachine()
	s := newServiceOnOpts(t, f, st, Options{Devices: devs})

	// Run multiple times to confirm zero map-iteration nondeterminism.
	var firstBytes []byte
	for iter := range 5 {
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatalf("iter %d: expected non-nil Throughput", iter)
		}
		if tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("iter %d: expected all sub-sources known, got %+v", iter, tp)
		}
		if tp.TotalTokens24h != wantTotal24h || tp.TotalTokens7d != wantTotal7d {
			t.Fatalf("iter %d: tokens 24h=%d (want %d) 7d=%d (want %d)", iter, tp.TotalTokens24h, wantTotal24h, tp.TotalTokens7d, wantTotal7d)
		}
		if tp.AvgDailyTokens7d != wantTotal7d/7 {
			t.Fatalf("iter %d: avg_daily_tokens_7d=%d, want %d", iter, tp.AvgDailyTokens7d, wantTotal7d/7)
		}
		if tp.TotalTurns24h != wantTurns24h || tp.TotalTurns7d != wantTurns7d {
			t.Fatalf("iter %d: turns 24h=%d (want %d) 7d=%d (want %d)", iter, tp.TotalTurns24h, wantTurns24h, tp.TotalTurns7d, wantTurns7d)
		}
		if len(tp.ByMachine) != selfCheckThroughputTopLimit {
			t.Fatalf("iter %d: len(by_machine)=%d, want cap %d", iter, len(tp.ByMachine), selfCheckThroughputTopLimit)
		}
		if len(tp.ByEngine) != selfCheckThroughputTopLimit {
			t.Fatalf("iter %d: len(by_engine)=%d, want cap %d", iter, len(tp.ByEngine), selfCheckThroughputTopLimit)
		}
		if tp.ByMachine[0].MachineID != wireids.MachineID("node-01") || tp.ByMachine[0].MachineName != "Primary Box" {
			t.Fatalf("iter %d: by_machine[0]=%+v, want node-01 / Primary Box", iter, tp.ByMachine[0])
		}
		if tp.ByMachine[1].MachineID != wireids.MachineID("node-02") || tp.ByMachine[2].MachineID != wireids.MachineID("node-03") {
			t.Fatalf("iter %d: 24h tie-break failed: [1]=%+v [2]=%+v", iter, tp.ByMachine[1], tp.ByMachine[2])
		}
		if tp.ByMachine[3].MachineID != wireids.MachineID("node-04") || tp.ByMachine[4].MachineID != wireids.MachineID("node-05") {
			t.Fatalf("iter %d: name tie-break failed: [3]=%+v [4]=%+v", iter, tp.ByMachine[3], tp.ByMachine[4])
		}
		if tp.ByEngine[0].Engine != "claude" {
			t.Fatalf("iter %d: normalized engine[0]=%q, want claude", iter, tp.ByEngine[0].Engine)
		}
		// Verify zero-intervention healthy day stays non-actionable even with heavy throughput!
		if rep.Actionable() {
			t.Fatalf("iter %d: observational throughput MUST NOT make healthy report actionable", iter)
		}
		raw, err := json.Marshal(tp)
		if err != nil {
			t.Fatalf("iter %d: marshal throughput: %v", iter, err)
		}
		if iter == 0 {
			firstBytes = raw
		} else if string(raw) != string(firstBytes) {
			t.Fatalf("iter %d: nondeterministic throughput JSON:\nfirst=%s\ncurr =%s", iter, firstBytes, raw)
		}
	}
}

func TestSelfCheckThroughputDayNightBoundariesAcrossTimezones(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name string
		tz   string
	}{
		{name: "Asia/Shanghai (UTC+8)", tz: "Asia/Shanghai"},
		{name: "America/Los_Angeles (UTC-8)", tz: "America/Los_Angeles"},
		{name: "Asia/Kolkata (UTC+5:30)", tz: "Asia/Kolkata"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.tz)
			if err != nil {
				t.Fatalf("load tz %s: %v", tc.tz, err)
			}
			// Anchor at 2026-12-02 12:37:19 local (non-whole-hour boundary to exercise partial-hour spans).
			now := time.Date(2026, 12, 2, 12, 37, 19, 0, loc)

			// 4 exact boundary samples inside the trailing 24h window:
			//   - 2026-12-01 22:59 local -> DAY
			//   - 2026-12-01 23:00 local -> NIGHT
			//   - 2026-12-02 08:59 local -> NIGHT
			//   - 2026-12-02 09:00 local -> DAY
			// Plus 2 samples in [until-7d, until-24h) to verify 7d vs 24h separation:
			//   - 2026-11-28 15:00 local -> DAY (7d only)
			//   - 2026-11-28 03:00 local -> NIGHT (7d only)
			rows := []throughputUsageSample{
				{At: time.Date(2026, 12, 1, 22, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 1, 23, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 2, 8, 59, 0, 0, loc), Machine: "m1", Agent: "codex", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 2, 9, 0, 0, 0, loc), Machine: "m1", Agent: "codex", Input: 300, Requests: 3},
				// 7d-only
				{At: time.Date(2026, 11, 28, 15, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
				{At: time.Date(2026, 11, 28, 3, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 1500, Requests: 15},
			}

			st := &selfCheckThroughputTestStore{
				selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
				usageRows:          rows,
			}
			s := newServiceOn(t, newFakeHub().withMachine(), st)
			rep := s.selfCheckAt(ctx, now, loc, i18n.En, 24)
			tp := rep.Throughput
			if tp == nil {
				t.Fatal("expected non-nil Throughput")
			}
			if tp.Timezone != loc.String() {
				t.Fatalf("timezone = %q, want %q", tp.Timezone, loc.String())
			}
			if tp.NightWindow != selfCheckDefaultNightWindow {
				t.Fatalf("night_window = %q, want %q", tp.NightWindow, selfCheckDefaultNightWindow)
			}
			// 24h: day_tokens = 100+300 = 400, night_tokens = 200+400 = 600 -> night ratio = 0.6
			//      day_turns  = 1+3 = 4,       night_turns  = 2+4 = 6       -> night ratio = 0.6
			if tp.DayNight24h.DayTokens != 400 || tp.DayNight24h.NightTokens != 600 ||
				tp.DayNight24h.DayTurns != 4 || tp.DayNight24h.NightTurns != 6 {
				t.Fatalf("day_night_24h = %+v, want day=400/4 night=600/6", tp.DayNight24h)
			}
			if !approxEqual(tp.DayNight24h.NightTokenRatio, 0.6, 1e-9) || !approxEqual(tp.DayNight24h.NightTurnRatio, 0.6, 1e-9) {
				t.Fatalf("day_night_24h ratios = %+v, want 0.6/0.6", tp.DayNight24h)
			}
			// 7d: day_tokens = 400+500 = 900, night_tokens = 600+1500 = 2100 -> night ratio = 0.7
			//     day_turns  = 4+5 = 9,       night_turns  = 6+15 = 21       -> night ratio = 0.7
			if tp.DayNight7d.DayTokens != 900 || tp.DayNight7d.NightTokens != 2100 ||
				tp.DayNight7d.DayTurns != 9 || tp.DayNight7d.NightTurns != 21 {
				t.Fatalf("day_night_7d = %+v, want day=900/9 night=2100/21", tp.DayNight7d)
			}
			if !approxEqual(tp.DayNight7d.NightTokenRatio, 0.7, 1e-9) || !approxEqual(tp.DayNight7d.NightTurnRatio, 0.7, 1e-9) {
				t.Fatalf("day_night_7d ratios = %+v, want 0.7/0.7", tp.DayNight7d)
			}
		})
	}

	// End-to-end check with 500ns past whole hour verifies UsageSpans receives microsecond-unique bounds
	// (exhaustive DST and sub-hour boundary monotonicity tests live in assistant/autopull/policy_test.go).
	t.Run("sub-microsecond until normalizes cleanly end-to-end", func(t *testing.T) {
		nowNano := time.Date(2026, 12, 2, 14, 0, 0, 500, time.UTC)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows: []throughputUsageSample{
				{At: time.Date(2026, 12, 2, 13, 30, 0, 0, time.UTC), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, nowNano, time.UTC, i18n.En, 24)
		if rep.Throughput == nil || rep.Throughput.TotalTokens24h != 500 {
			t.Fatalf("unexpected throughput on sub-microsecond until: %+v", rep.Throughput)
		}
		for i := 1; i < len(st.lastUsageBounds); i++ {
			if st.lastUsageBounds[i].Sub(st.lastUsageBounds[i-1]) < time.Microsecond {
				t.Fatalf("duplicate or sub-µs bound at %d: %s vs %s", i, st.lastUsageBounds[i-1], st.lastUsageBounds[i])
			}
		}
	})
}

func TestSelfCheckThroughputSweepLinePeakConcurrency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	win24h := now.Add(-24 * time.Hour)

	// Subtest 1: Pure sweep-line edge cases (back-to-back timestamps, overlaps, clipping).
	t.Run("sweep-line exact timestamp ordering and clipping", func(t *testing.T) {
		t0 := now.Add(-4 * time.Hour)
		t1 := now.Add(-3 * time.Hour)
		t2 := now.Add(-2 * time.Hour)
		// Back-to-back touching intervals [t0, t1) and [t1, t2) MUST yield peak 1 (never 2!).
		touching := []workerInterval{{start: t0, end: t1}, {start: t1, end: t2}}
		if got := peakConcurrentIntervals(touching, win24h, now); got != 1 {
			t.Fatalf("touching intervals peak = %d, want 1", got)
		}
		// Overlapping intervals + cross-window start clipped to win24h:
		//   w1: [win24h - 30m, win24h + 20m) -> clipped [win24h, win24h + 20m)
		//   w2: [win24h + 5m,  win24h + 25m)
		//   w3: [win24h + 10m, win24h + 15m)
		//   w4: [win24h - 2h,  win24h)       -> ends right at win24h, strictly excluded!
		ivs := []workerInterval{
			{start: win24h.Add(-30 * time.Minute), end: win24h.Add(20 * time.Minute)},
			{start: win24h.Add(5 * time.Minute), end: win24h.Add(25 * time.Minute)},
			{start: win24h.Add(10 * time.Minute), end: win24h.Add(15 * time.Minute)},
			{start: win24h.Add(-2 * time.Hour), end: win24h},
		}
		if got := peakConcurrentIntervals(ivs, win24h, now); got != 3 {
			t.Fatalf("clipped overlapping peak = %d, want 3", got)
		}
	})

	// Subtest 2: P1-3 regression — 5-day-old orphan starts followed by late triaged/withdrawn/liveWorkers
	// MUST be capped at selfCheckWorkerOpenCap and NEVER fabricate multi-day overlaps into the 24h peak!
	t.Run("multi-day orphan starts capped on triaged withdrawn and liveWorkers", func(t *testing.T) {
		fiveDaysAgo := now.Add(-5 * 24 * time.Hour)
		events := []db.WorkEvent{
			// Orphan A: resumed 5d ago, closed by late triaged 1h ago -> capped to [5d ago, 5d ago + 2h]!
			{At: fiveDaysAgo, MachineID: "m1", SessionID: "orphan-triaged", Kind: "resumed"},
			{At: now.Add(-1 * time.Hour), MachineID: "m1", SessionID: "orphan-triaged", Kind: "triaged"},
			// Orphan B: resumed 5d ago, closed by late withdrawn(gone) 1h ago -> capped to [5d ago, 5d ago + 2h]!
			{At: fiveDaysAgo.Add(4 * time.Hour), MachineID: "m1", SessionID: "orphan-withdrawn", Kind: "resumed"},
			{At: now.Add(-1 * time.Hour), MachineID: "m1", SessionID: "orphan-withdrawn", Kind: "withdrawn", Detail: map[string]any{"by": "gone"}},
			// Orphan C: resumed 5d ago, unclosed, AND session happens to be live working right now ->
			// old start capped to [5d ago + 8h, 5d ago + 10h], MUST NOT stretch across 5 days to overlap 12h-ago worker!
			{At: fiveDaysAgo.Add(8 * time.Hour), MachineID: "m1", SessionID: "orphan-live-again", Kind: "resumed"},
			// Single real 24h worker running 12h ago (no overlap with anything else) -> 24h peak MUST be 1, NOT 4!
			{At: now.Add(-12 * time.Hour), MachineID: "m2", SessionID: "real-24h", Kind: "resumed"},
			{At: now.Add(-11*time.Hour - 30*time.Minute), MachineID: "m2", SessionID: "real-24h", Kind: "triaged"},
		}
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			workEvents:         events,
		}
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines:    []devices.Summary{{ID: "m1", Name: "Box 1", Online: true, Reachable: true}},
			sessions: map[string][]proto.Session{
				"m1": {{SessionID: "orphan-live-again", Status: proto.StatusWorking, Cwd: "/work/repo"}},
			},
		}
		s := newServiceOnOpts(t, newFakeHub().withMachine(), st, Options{Devices: devs})
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.CurrentActiveWorkers != 1 {
			t.Fatalf("current_active_workers = %d, want 1", tp.CurrentActiveWorkers)
		}
		if tp.PeakConcurrentWorkers24h != 1 {
			t.Fatalf("orphan multi-day intervals leaked into 24h peak: got %d, want 1", tp.PeakConcurrentWorkers24h)
		}
		if tp.PeakConcurrentWorkers7d != 1 {
			t.Fatalf("non-overlapping capped 7d intervals inflated 7d peak: got %d, want 1", tp.PeakConcurrentWorkers7d)
		}
	})

	// Subtest 3: End-to-end session_work_events + P1-2 decorated listedSessions filtering
	// (HiddenByDirectory, StateNeedsYou pending card, background_supervisor, assistant, offline & unlisted machines).
	t.Run("work events + samples + decorated reachable live workers", func(t *testing.T) {
		events := []db.WorkEvent{
			// 3 days ago: 4 overlapping workers in 7d window -> 7d peak = 4!
			{At: now.Add(-72 * time.Hour), MachineID: "m1", SessionID: "w7-1", Kind: "resumed"},
			{At: now.Add(-72*time.Hour + 5*time.Minute), MachineID: "m1", SessionID: "w7-2", Kind: "continued"},
			{At: now.Add(-72*time.Hour + 10*time.Minute), MachineID: "m2", SessionID: "w7-3", Kind: "woke"},
			{At: now.Add(-72*time.Hour + 12*time.Minute), MachineID: "m2", SessionID: "w7-4", Kind: "limit_continued"},
			{At: now.Add(-72*time.Hour + 20*time.Minute), MachineID: "m1", SessionID: "w7-1", Kind: "triaged"},
			{At: now.Add(-72*time.Hour + 25*time.Minute), MachineID: "m1", SessionID: "w7-2", Kind: "failed"},
			{At: now.Add(-72*time.Hour + 30*time.Minute), MachineID: "m2", SessionID: "w7-3", Kind: "withdrawn", Detail: map[string]any{"by": "gone"}},
			{At: now.Add(-72*time.Hour + 35*time.Minute), MachineID: "m2", SessionID: "w7-4", Kind: "triaged"},
			// Cross-24h boundary worker: starts 30m before win24h, ends 15m after win24h -> active at win24h..win24h+15m!
			{At: win24h.Add(-30 * time.Minute), MachineID: "m1", SessionID: "cross-1", Kind: "resumed"},
			// Duplicate start (woke + resumed 2s apart) for same session MUST NOT double-count itself!
			{At: win24h.Add(5 * time.Minute), MachineID: "m1", SessionID: "cross-2", Kind: "woke"},
			{At: win24h.Add(5*time.Minute + 2*time.Second), MachineID: "m1", SessionID: "cross-2", Kind: "resumed"},
			{At: win24h.Add(15 * time.Minute), MachineID: "m1", SessionID: "cross-1", Kind: "triaged"},
			{At: win24h.Add(20 * time.Minute), MachineID: "m1", SessionID: "cross-2", Kind: "triaged"},
			// Recent unclosed active session (20m ago) -> extends to now!
			{At: now.Add(-20 * time.Minute), MachineID: "m2", SessionID: "recent-open", Kind: "resumed"},
			// 5-minute periodic sample in 24h showing 3 working sessions -> raises 24h peak to 3!
			{At: now.Add(-6 * time.Hour), Kind: "sample", Detail: map[string]any{proto.StateWorking: float64(3), proto.StateUnread: float64(5)}},
		}

		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			workEvents:         events,
		}
		// Configure bg-sup-1 as background supervisor on m1 so decorateInventory marks it Assistant=true.
		if err := st.PutSetting(ctx, settingsKey, Settings{
			MachineID:                     "m1",
			BackgroundSupervisor:          "bg-sup-1",
			BackgroundSupervisorMachineID: "m1",
		}); err != nil {
			t.Fatal(err)
		}
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines: []devices.Summary{
				{ID: "m1", Name: "Box 1", Home: "/home/dev", Online: true, Reachable: true},
				{ID: "m2", Name: "Box 2", Home: "/home/dev", Online: true, Reachable: true},
				{ID: "m-offline", Name: "Offline Box", Home: "/home/dev", Online: false, Reachable: false},
				{ID: "m-unlisted", Name: "Unlisted Box", Home: "/home/dev", Online: true, Reachable: true},
			},
			shown: map[string]devices.Shown{
				"m1":         {Listed: true},
				"m2":         {Listed: true},
				"m-offline":  {Listed: true},
				"m-unlisted": {Listed: false},
			},
			sessions: map[string][]proto.Session{
				"m1": {
					// Real active worker -> COUNTED!
					{SessionID: "worker-active-1", Status: proto.StatusWorking, Cwd: "/work/app"},
					// Working status BUT has a pending approval card in s.fleet.interactions -> decorated StateNeedsYou, EXCLUDED!
					{SessionID: "worker-stuck-card", Status: proto.StatusWorking, Cwd: "/work/app"},
					// Inside hidden directory rule -> HiddenByDirectory() == true after listedSessions, EXCLUDED!
					{SessionID: "worker-hidden-dir", Status: proto.StatusWorking, Cwd: "/work/hidden-proj"},
					// Background supervisor -> decorated Assistant == true via backgroundMatcher, EXCLUDED!
					{SessionID: "bg-sup-1", Status: proto.StatusWorking, Cwd: "/work/other"},
					// Main assistant in assistant directory -> decorated Assistant == true, EXCLUDED!
					{SessionID: "main-chat", Status: proto.StatusWorking, Cwd: "/home/dev/.persona/assistant"},
					// Offline session -> EXCLUDED!
					{SessionID: "offline-1", Status: proto.StatusOffline, Cwd: "/work/app"},
				},
				"m2": {
					// Real active worker on second reachable machine -> COUNTED!
					{SessionID: "worker-active-2", Status: proto.StatusWorking, Cwd: "/work/service"},
				},
				"m-offline": {
					// Unreachable machine stale working session -> EXCLUDED!
					{SessionID: "stale-offline-worker", Status: proto.StatusWorking, Cwd: "/work/app"},
				},
				"m-unlisted": {
					// Reachable machine whose sessions are not listed yet -> EXCLUDED!
					{SessionID: "unlisted-worker", Status: proto.StatusWorking, Cwd: "/work/app"},
				},
			},
		}
		hidden := &selfCheckHiddenDirs{
			rules: map[string][]proto.HiddenAgentDir{
				"m1": {{Pattern: "/work/hidden-proj", Enabled: true, Action: proto.AgentDirHide}},
			},
			homes: map[string]string{"m1": "/home/dev"},
		}
		s := newServiceOnOpts(t, newFakeHub().withMachine(), st, Options{Devices: devs, AgentDirs: hidden})
		// Inject a live pending interaction for worker-stuck-card so decorateInventory transitions it to StateNeedsYou.
		pendCard(s, cardbooktest.Card{
			Ix: proto.Interaction{ID: "ix-stuck-1", MachineID: "m1", SessionID: "worker-stuck-card", Kind: proto.IxPermission},
		})

		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.WorkersUnknown {
			t.Fatalf("expected WorkersUnknown == false, got %+v", tp)
		}
		if tp.CurrentActiveWorkers != 2 {
			t.Fatalf("current_active_workers = %d, want 2 (only worker-active-1 + worker-active-2)", tp.CurrentActiveWorkers)
		}
		if tp.PeakConcurrentWorkers24h != 3 {
			t.Fatalf("peak_concurrent_workers_24h = %d, want 3", tp.PeakConcurrentWorkers24h)
		}
		if tp.PeakConcurrentWorkers7d != 4 {
			t.Fatalf("peak_concurrent_workers_7d = %d, want 4", tp.PeakConcurrentWorkers7d)
		}
	})
}

func TestSelfCheckThroughputInterventionsPer1kTurnsAndZeroDivisionSafety(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	in24h := now.Add(-2 * time.Hour)
	in7dOnly := now.Add(-72 * time.Hour)
	old8d := now.Add(-8 * 24 * time.Hour)
	atUntil := now

	t.Run("normal 24h and 7d intervention rates", func(t *testing.T) {
		cards := []db.NorthStarCard{
			// 5 manual interventions in 24h
			{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
			{ID: "m2", Kind: proto.IxPermission, UserNotifiedAt: &in24h},
			{ID: "m3", Kind: proto.IxPermission, UserNotifiedAt: &in24h},
			{ID: "m4", Kind: proto.IxPlan, UserNotifiedAt: &in24h},
			{ID: "m5", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
			// Auto-authorized & /tmp probe & exact-until & 8d-old MUST NOT count!
			{ID: "auto-1", Kind: proto.IxPermission, AutoAuthorizedAt: &in24h},
			{ID: "probe-1", Kind: proto.IxPermission, Cwd: "/tmp/test-probe", UserNotifiedAt: &in24h},
			{ID: "until-1", Kind: proto.IxQuestion, UserNotifiedAt: &atUntil},
			{ID: "old-1", Kind: proto.IxQuestion, UserNotifiedAt: &old8d},
		}
		// 16 additional manual interventions in [until-7d, until-24h) -> total 7d = 21
		for i := range 16 {
			cards = append(cards, db.NorthStarCard{
				ID: fmt.Sprintf("w7-%d", i), Kind: proto.IxPermission, UserNotifiedAt: &in7dOnly,
			})
		}

		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}, nsCards: cards},
			usageRows: []throughputUsageSample{
				{At: in24h, Machine: "box-1", Agent: "claude", Input: 10000, Requests: 2500},
				{At: in7dOnly, Machine: "box-1", Agent: "claude", Input: 30000, Requests: 7500},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.HumanInterventions24h != 5 || tp.HumanInterventions7d != 21 {
			t.Fatalf("interventions 24h=%d 7d=%d, want 5 and 21", tp.HumanInterventions24h, tp.HumanInterventions7d)
		}
		if tp.TotalTurns24h != 2500 || tp.TotalTurns7d != 10000 {
			t.Fatalf("turns 24h=%d 7d=%d, want 2500 and 10000", tp.TotalTurns24h, tp.TotalTurns7d)
		}
		// 5 / 2500 * 1000 = 2.0 ; 21 / 10000 * 1000 = 2.1
		if !approxEqual(tp.InterventionsPer1kTurns24h, 2.0, 1e-9) {
			t.Fatalf("interventions_per_1k_turns_24h = %v, want 2.0", tp.InterventionsPer1kTurns24h)
		}
		if !approxEqual(tp.InterventionsPer1kTurns7d, 2.1, 1e-9) {
			t.Fatalf("interventions_per_1k_turns_7d = %v, want 2.1", tp.InterventionsPer1kTurns7d)
		}
		if _, err := json.Marshal(rep); err != nil {
			t.Fatalf("json.Marshal(rep): %v", err)
		}
	})

	t.Run("hours=168 reuses prefetched 7d NorthStarCards without duplicate DB query", func(t *testing.T) {
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
					{ID: "m2", Kind: proto.IxPermission, UserNotifiedAt: &in7dOnly},
				},
			},
			usageRows: []throughputUsageSample{
				{At: in24h, Machine: "box-1", Agent: "claude", Input: 1000, Requests: 1000},
				{At: in7dOnly, Machine: "box-1", Agent: "claude", Input: 1000, Requests: 1000},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 168)
		if got := st.northStarCalls.Load(); got != 1 {
			t.Fatalf("NorthStarCards calls for hours=168 = %d, want 1 (reused)", got)
		}
		if rep.Throughput == nil || rep.Throughput.HumanInterventions24h != 1 || rep.Throughput.HumanInterventions7d != 2 {
			t.Fatalf("unexpected reused 7d throughput counts: %+v", rep.Throughput)
		}
	})

	t.Run("zero turns returns finite 0 and marshals cleanly", func(t *testing.T) {
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
				},
			},
			// Zero usage rows -> total_turns == 0, total_tokens == 0!
			usageRows: nil,
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.InterventionsPer1kTurns24h != 0 || tp.InterventionsPer1kTurns7d != 0 ||
			tp.DayNight24h.NightTurnRatio != 0 || tp.DayNight24h.NightTokenRatio != 0 ||
			tp.DayNight7d.NightTurnRatio != 0 || tp.DayNight7d.NightTokenRatio != 0 {
			t.Fatalf("expected all zero-denominator ratios/rates == 0, got %+v", tp)
		}
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatalf("json.Marshal failed on zero-turn report: %v", err)
		}
		if strings.Contains(string(raw), "NaN") || strings.Contains(string(raw), "Inf") {
			t.Fatalf("non-finite JSON output: %s", raw)
		}
	})

	t.Run("confirmationStore fallback when northStarStore absent", func(t *testing.T) {
		s := newServiceOn(t, newFakeHub().withMachine(), &selfCheckConfirmOnlyStore{
			memStore: &memStore{},
			confirmCounts: []db.ConfirmationCount{
				{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxPermission, UserNotified: 3},
			},
		})
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		if rep.Throughput == nil || rep.Throughput.InterventionsUnknown ||
			rep.Throughput.HumanInterventions24h != 3 || rep.Throughput.HumanInterventions7d != 3 ||
			!rep.Throughput.UsageUnknown || !rep.Throughput.WorkersUnknown {
			t.Fatalf("unexpected confirm-only throughput: %+v", rep.Throughput)
		}
	})
}

func TestSelfCheckThroughputFailOpenPrivacyAndHTTP200(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	t.Run("nil store and bare memStore return 200 with Throughput nil", func(t *testing.T) {
		for name, st := range map[string]Store{"nil": nil, "memStore": &memStore{}} {
			t.Run(name, func(t *testing.T) {
				s := newServiceOn(t, newFakeHub().withMachine(), st)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
				}
				var got assistantwire.SelfCheckReport
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if got.Throughput != nil {
					t.Fatalf("expected nil Throughput when no sources available, got %+v", got.Throughput)
				}
			})
		}
	})

	// P1-1 regression: even with production non-nil Devices configured, total DB failure MUST fail-open
	// to Throughput == nil, and work-events-only DB failure MUST set WorkersUnknown == true (never masked by live Devices).
	t.Run("production non-nil Devices does not mask work-events or total DB failures", func(t *testing.T) {
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines:    []devices.Summary{{ID: "m1", Name: "Box 1", Online: true, Reachable: true}},
			sessions: map[string][]proto.Session{
				"m1": {{SessionID: "live-1", Status: proto.StatusWorking, Cwd: "/work/app"}},
			},
		}

		// Case A: All DB sub-sources fail while Devices is non-nil -> HTTP 200 with Throughput == nil.
		stAllErr := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore:   &memStore{},
				nsErr:      errors.New("cards query timeout"),
				confirmErr: errors.New("confirm query timeout"),
			},
			usageMachineErr: errors.New("usage query timeout"),
			usageAgentErr:   errors.New("agent usage timeout"),
			workEventsErr:   errors.New("work events timeout"),
		}
		sAllErr := newServiceOnOpts(t, newFakeHub().withMachine(), stAllErr, Options{Devices: devs})
		w := httptest.NewRecorder()
		sAllErr.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		var got assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Throughput != nil {
			t.Fatalf("expected nil Throughput on total DB failure with non-nil Devices, got %+v", got.Throughput)
		}

		// Case B: Only WorkEventsBetween fails while Devices is non-nil -> WorkersUnknown MUST be true and peaks 0!
		in24h := now.Add(-1 * time.Hour)
		stWorkErr := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows:          []throughputUsageSample{{At: in24h, Machine: "m1", Agent: "claude", Input: 500, Requests: 5}},
			workEventsErr:      errors.New("session_work_events timeout"),
		}
		sWorkErr := newServiceOnOpts(t, newFakeHub().withMachine(), stWorkErr, Options{Devices: devs})
		rep := sWorkErr.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput when usage & interventions succeeded")
		}
		if !tp.WorkersUnknown {
			t.Fatalf("WorkersUnknown must be true when WorkEventsBetween fails even with non-nil Devices: %+v", tp)
		}
		if tp.CurrentActiveWorkers != 1 || tp.PeakConcurrentWorkers24h != 0 || tp.PeakConcurrentWorkers7d != 0 {
			t.Fatalf("expected live=1 and unknown historical peaks=0/0, got %+v", tp)
		}
	})

	// P2-2 regression: UsageByAgent failure MUST mark UsageUnknown == true while retaining machine totals.
	t.Run("partial UsageByAgent error sets UsageUnknown true while preserving machine totals", func(t *testing.T) {
		in24h := now.Add(-1 * time.Hour)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h}},
			},
			usageRows:     []throughputUsageSample{{At: in24h, Machine: "m1", Agent: "claude", Input: 1000, Requests: 1000}},
			usageAgentErr: errors.New("agent span query failed"),
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil || !tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("expected UsageUnknown=true on UsageByAgent error, got %+v", tp)
		}
		if tp.TotalTokens24h != 1000 || len(tp.ByMachine) != 1 || len(tp.ByEngine) != 0 || !approxEqual(tp.InterventionsPer1kTurns24h, 1.0, 1e-9) {
			t.Fatalf("unexpected partial UsageByAgent fallback: %+v", tp)
		}
	})

	t.Run("partial usage error keeps worker and intervention metrics", func(t *testing.T) {
		in24h := now.Add(-1 * time.Hour)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h}},
			},
			usageMachineErr: errors.New("usage table busy"),
			workEvents: []db.WorkEvent{
				{At: in24h, Kind: "sample", Detail: map[string]any{proto.StateWorking: 2}},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil || !tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("unexpected partial fail-open state: %+v", tp)
		}
		if tp.PeakConcurrentWorkers24h != 2 || tp.HumanInterventions24h != 1 || tp.InterventionsPer1kTurns24h != 0 {
			t.Fatalf("partial metrics mismatch: %+v", tp)
		}
	})

	t.Run("cancelled context fails open immediately", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows:          []throughputUsageSample{{At: now.Add(-time.Hour), Machine: "m1", Agent: "claude", Input: 100, Requests: 1}},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		if tp := s.collectSelfCheckThroughput(cctx, now, time.UTC, nil, false); tp != nil {
			t.Fatalf("expected nil Throughput on canceled ctx, got %+v", tp)
		}
	})

	// P2-1 regression: quiet daily digest and briefing lines skip 7d throughput DB queries completely.
	t.Run("selfCheckReportText and selfCheckBriefLines skip throughput queries", func(t *testing.T) {
		recent := now.Add(-30 * time.Minute)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &recent}},
			},
			usageRows: []throughputUsageSample{{At: recent, Machine: "box-1", Agent: "claude", Input: 5000, Requests: 50}},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		_ = s.selfCheckReportText(ctx, now)
		_ = s.selfCheckBriefLines(ctx, i18n.En, now, time.UTC)
		if got := st.usageCalls.Load(); got != 0 {
			t.Fatalf("quiet digest/briefing ran %d UsageSpans queries, want 0", got)
		}
		if got := st.workEventCalls.Load(); got != 0 {
			t.Fatalf("quiet digest/briefing ran %d WorkEventsBetween queries, want 0", got)
		}
	})

	t.Run("privacy and zero pollution of Actionable and quiet digest", func(t *testing.T) {
		recent := now.Add(-30 * time.Minute)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{
						ID:               "a1",
						Kind:             proto.IxPermission,
						ToolName:         "message_send",
						Cwd:              "/Users/private/secret-health-repo",
						SessionTitle:     "Confidential Medical Lab Results",
						AutoAuthorizedAt: &recent,
					},
				},
			},
			usageRows: []throughputUsageSample{
				{At: recent, Machine: "box-1", Agent: "claude", Input: 5000000, Output: 1000000, Requests: 500},
			},
			workEvents: []db.WorkEvent{
				{At: recent, Kind: "sample", Detail: map[string]any{proto.StateWorking: 6}},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		if rep.Actionable() {
			t.Fatalf("healthy day with high throughput must NOT be actionable: recs=%+v", rep.Recommendations)
		}
		if text := s.selfCheckReportText(ctx, now); text != "" {
			t.Fatalf("quiet daily digest must stay empty on healthy day, got:\n%s", text)
		}
		raw, err := json.Marshal(rep.Throughput)
		if err != nil {
			t.Fatalf("marshal throughput: %v", err)
		}
		sraw := string(raw)
		for _, forbidden := range []string{"secret-health-repo", "Confidential Medical", "Lab Results", "/Users/"} {
			if strings.Contains(sraw, forbidden) {
				t.Fatalf("throughput payload leaked private string %q: %s", forbidden, sraw)
			}
		}
	})
}

func TestSelfCheckThroughputQuietHoursAlignmentAndNightWindow(t *testing.T) {
	ctx := context.Background()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	now := time.Date(2026, 12, 4, 16, 37, 19, 0, loc)
	cases := []struct {
		name, qh, wantWin                string
		rows                             []throughputUsageSample
		day24, night24, dayT24, nightT24 int64
		day7, night7, dayT7, nightT7     int64
	}{
		{
			name: "cross_midnight_23_00_to_10_00", qh: "23:00-10:00", wantWin: "23:00-10:00",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 3, 22, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 3, 23, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 4, 9, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 300, Requests: 3},
				{At: time.Date(2026, 12, 4, 9, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 4, 10, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
				{At: time.Date(2026, 11, 30, 9, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 1000, Requests: 10},
				{At: time.Date(2026, 11, 30, 10, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
			day24: 600, night24: 900, dayT24: 6, nightT24: 9,
			day7: 1100, night7: 1900, dayT7: 11, nightT7: 19,
		},
		{
			name: "sub_hour_22_30_to_07_30", qh: "22:30-07:30", wantWin: "22:30-07:30",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 3, 22, 15, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 3, 22, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 4, 7, 15, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 4, 7, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
			day24: 600, night24: 600, dayT24: 6, nightT24: 6, day7: 600, night7: 600, dayT7: 6, nightT7: 6,
		},
		{
			name: "same_hour_13_15_to_13_45", qh: "13:15-13:45", wantWin: "13:15-13:45",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 4, 13, 10, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 4, 13, 20, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 250, Requests: 2},
				{At: time.Date(2026, 12, 4, 13, 50, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 150, Requests: 3},
			},
			day24: 250, night24: 250, dayT24: 4, nightT24: 2, day7: 250, night7: 250, dayT7: 4, nightT7: 2,
		},
		{
			name: "invalid_fallback_23_00_to_08_59", qh: "25:00-08:00", wantWin: "23:00-08:59",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 4, 8, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 4, 9, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 300, Requests: 3},
			},
			day24: 300, night24: 200, dayT24: 3, nightT24: 2, day7: 300, night7: 200, dayT7: 3, nightT7: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &selfCheckThroughputTestStore{selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}}, usageRows: tc.rows}
			s := newServiceOn(t, newFakeHub().withMachine(), st)
			setSettings(t, s, func(v *Settings) { v.TodosV2QuietHours = tc.qh })
			tp := s.selfCheckAt(ctx, now, loc, i18n.En, 24).Throughput
			if tp == nil || tp.NightWindow != tc.wantWin ||
				tp.DayNight24h.DayTokens != tc.day24 || tp.DayNight24h.NightTokens != tc.night24 ||
				tp.DayNight24h.DayTurns != tc.dayT24 || tp.DayNight24h.NightTurns != tc.nightT24 ||
				tp.DayNight7d.DayTokens != tc.day7 || tp.DayNight7d.NightTokens != tc.night7 ||
				tp.DayNight7d.DayTurns != tc.dayT7 || tp.DayNight7d.NightTurns != tc.nightT7 {
				t.Fatalf("case %s mismatch: %+v", tc.name, tp)
			}
		})
	}
}
