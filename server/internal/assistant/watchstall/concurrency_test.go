package watchstall

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type pureScenarioResult struct {
	eval          Case
	evalOK        bool
	evalWatch     Case
	evalWatchOK   bool
	boundsMax     time.Duration
	boundsStall   time.Duration
	projection    View
	validation    string
	intValues     []int
	healthFire    bool
	healthReason  string
	healthEpisode time.Time
	episodeKey    string
	markerKey     string
	terminalKey   string
	parsedEpisode string
	deliveryWhy   string
	deliveryHours int
	deliveryOK    bool
	entry         prompts.SuperviseEntry
	entryOK       bool
	entryRetry    bool
	plans         []Plan
	parkStart     time.Time
	age           int
	recipient     string
	beforeUntil   bool
	escalateAfter time.Duration
	patchedView   View
	stall         stallDecision
	stallOK       bool
	hash          string
}

type pureScenario struct {
	now        time.Time
	parkAt     time.Time
	cfg        Settings
	watch      db.ParkWatchCondition
	obs        db.ParkWatchObservation
	baseDst    Settings
	patch      Settings
	steps      []ParkStep
	recorded   map[string]bool
	recordedFn func(string) bool
}

func newPureScenario() *pureScenario {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	parkAt := now.Add(-5 * time.Hour)
	lastChange := now.Add(-2 * time.Hour)
	sc := &pureScenario{
		now:    now,
		parkAt: parkAt,
		cfg: Settings{stored{
			WatchMaxWaitMinutes:       intPtr(240),
			WatchStallAfterMinutes:    intPtr(90),
			WatchStallEscalateMinutes: intPtr(30),
		}},
		watch: db.ParkWatchCondition{MaxWaitS: 4 * 3600, StallAfterS: 3600},
		obs: db.ParkWatchObservation{
			CheckedAt:    lastChange.Add(time.Minute),
			LastChangeAt: lastChange,
			Result: proto.RoutineCheckResult{
				OutputHash: "hash1234567890",
				Summary:    "latest reading",
			},
		},
		baseDst: Settings{stored{
			WatchMaxWaitMinutes:       intPtr(60),
			WatchStallAfterMinutes:    intPtr(30),
			WatchStallEscalateMinutes: intPtr(10),
		}},
		patch: Settings{stored{
			WatchMaxWaitMinutes:       intPtr(120),
			WatchStallEscalateMinutes: intPtr(15),
		}},
		steps: []ParkStep{
			NewParkStep(now.Add(-6*time.Hour), true),
			NewParkStep(now.Add(-4*time.Hour), false),
			NewParkStep(now.Add(-2*time.Hour), true),
			NewParkStep(now.Add(-time.Hour), true),
		},
	}
	sc.recorded = map[string]bool{
		MarkerKey("todo_t", "todo_s1", now.Add(-5*time.Hour)): true,
	}
	sc.recordedFn = func(key string) bool { return sc.recorded[key] }
	return sc
}

func (sc *pureScenario) run() pureScenarioResult {
	var out pureScenarioResult
	until := sc.now.Add(6 * time.Hour)
	out.eval, out.evalOK = Evaluate(sc.cfg, sc.parkAt, until, sc.watch, &sc.obs, sc.now)
	out.evalWatch, out.evalWatchOK = EvaluateWatch(sc.cfg, false, "watch", &sc.watch, &sc.obs, sc.parkAt, until, sc.now)
	out.boundsMax, out.boundsStall = Bounds(sc.cfg, sc.watch)
	out.projection = Projection(sc.cfg)
	out.validation = settingsFromPointers(intPtr(1441), nil, nil).Invalid()
	for _, name := range IntNames {
		out.intValues = append(out.intValues, IntValue(sc.cfg, name))
	}
	out.healthFire, out.healthReason, out.healthEpisode = HealthFire(sc.now.Add(-5*time.Hour), sc.parkAt, sc.now, true, false, DefaultHealthAfter)
	episode := sc.now.Add(-5 * time.Hour)
	out.episodeKey = EpisodeKey(episode)
	out.markerKey = MarkerKey("todo_t", "todo_s1", episode)
	out.terminalKey = TerminalMarkerKey("todo_t", "done", "todo_s1")
	out.parsedEpisode = EpisodeFromMarkerKey(out.markerKey)
	out.deliveryWhy, out.deliveryHours, out.deliveryOK = HealthDelivery(
		ReasonLongPark, 5, EpisodeKey(sc.parkAt), sc.now.Add(-6*time.Hour), sc.parkAt, true, false, sc.now)
	out.entry, out.entryOK, out.entryRetry = EntryForSignal(
		"English", "todo_s1", "Source", "todo_t", "Target", ReasonLongPark, 5,
		EpisodeKey(sc.parkAt), sc.now.Add(-6*time.Hour), sc.parkAt, true, false,
		"done", []string{"done"}, "https://example.test/todo_s1", false, sc.now)
	out.plans = PlansForSources("todo_t", sc.now.Add(-5*time.Hour), sc.parkAt, sc.now, true, false,
		[]string{"todo_s1", "todo_s2"}, sc.recordedFn, DefaultHealthAfter)
	out.parkStart = ContinuousParkStart(sc.steps)
	out.age = AgeHours(sc.now.Add(-5*time.Hour), sc.now)
	out.recipient = Recipient("supervisor", "origin", "background", "main", false)
	out.beforeUntil = MaxWaitBeforeUntil(3600, time.Hour+time.Second)
	out.escalateAfter = EscalateAfter(60, time.Minute)
	dst := sc.baseDst
	ApplyPatch(&dst, &sc.patch)
	out.patchedView = Projection(dst)
	out.stall, out.stallOK = watchStall(sc.parkAt, sc.obs, 4*time.Hour, 90*time.Minute, sc.now)
	out.hash = hashPrefix("  hash1234567890  ")
	return out
}

func TestConcurrentPureCallsShareNoState(t *testing.T) {
	sc := newPureScenario()
	baseline := sc.run()
	if !baseline.evalOK || baseline.eval.Cause != CauseUnchanged ||
		!baseline.evalWatchOK || baseline.evalWatch != baseline.eval ||
		!baseline.healthFire || baseline.healthReason != ReasonLongPark ||
		!baseline.deliveryOK || baseline.deliveryHours != 5 ||
		!baseline.entryOK || baseline.entryRetry ||
		len(baseline.plans) != 1 || baseline.plans[0].SourceID() != "todo_s2" ||
		baseline.age != 5 || baseline.recipient != "supervisor" || !baseline.beforeUntil ||
		baseline.escalateAfter != time.Minute ||
		baseline.patchedView != (View{WatchStallGuard: true, WatchMaxWaitMinutes: 120, WatchStallAfterMinutes: 30, WatchStallEscalateMinute: 15}) ||
		!baseline.stallOK || baseline.stall.Kind != stallUnchanged || baseline.hash != "hash12345678" {
		t.Fatalf("baseline fixture did not exercise all branches: %+v", baseline)
	}

	cfgMax := *sc.cfg.v.WatchMaxWaitMinutes
	cfgStall := *sc.cfg.v.WatchStallAfterMinutes
	cfgEsc := *sc.cfg.v.WatchStallEscalateMinutes
	patchMax := *sc.patch.v.WatchMaxWaitMinutes
	patchEsc := *sc.patch.v.WatchStallEscalateMinutes
	recordedBefore := len(sc.recorded)

	const workers = 8
	const iterations = 12
	results := make([][]pureScenarioResult, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			local := make([]pureScenarioResult, iterations)
			for i := 0; i < iterations; i++ {
				local[i] = sc.run()
			}
			results[worker] = local
		}(w)
	}
	close(start)
	wg.Wait()

	for w, local := range results {
		if len(local) != iterations {
			t.Fatalf("worker %d produced %d results, want %d", w, len(local), iterations)
		}
		for i, got := range local {
			if !reflect.DeepEqual(got, baseline) {
				t.Fatalf("worker %d iteration %d diverged:\ngot  %+v\nwant %+v", w, i, got, baseline)
			}
		}
	}

	if sc.cfg.v.WatchStallGuard != nil || *sc.cfg.v.WatchMaxWaitMinutes != cfgMax ||
		*sc.cfg.v.WatchStallAfterMinutes != cfgStall || *sc.cfg.v.WatchStallEscalateMinutes != cfgEsc ||
		*sc.patch.v.WatchMaxWaitMinutes != patchMax || *sc.patch.v.WatchStallEscalateMinutes != patchEsc ||
		len(sc.recorded) != recordedBefore {
		t.Fatal("shared read-only inputs were mutated by concurrent calls")
	}
	if sc.obs.Result.OutputHash != "hash1234567890" || sc.obs.Result.Summary != "latest reading" ||
		!sc.obs.CheckedAt.Equal(sc.now.Add(-2*time.Hour+time.Minute)) {
		t.Fatalf("shared observation was mutated: %+v", sc.obs)
	}
}
