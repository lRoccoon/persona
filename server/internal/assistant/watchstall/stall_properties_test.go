package watchstall

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// stallHistoryModel is an independent event-history model for one command watch. It tracks
// only the observable facts the stall rule needs: the last change instant and hash, whether a
// later successful poll confirmed the frozen reading, and the latest failure/hit state.
type stallHistoryModel struct {
	parkAt     time.Time
	maxWait    time.Duration
	stallAfter time.Duration
	checkedAt  time.Time
	lastChange time.Time
	hash       string
	confirmed  bool
	failed     bool
	hit        bool
}

func (m *stallHistoryModel) reading(at time.Time, hash string) {
	switch {
	case m.lastChange.IsZero() || hash != m.hash:
		m.hash = hash
		m.lastChange = at
		m.confirmed = false
	case at.After(m.lastChange):
		m.confirmed = true
	}
	m.checkedAt = at
	m.failed = false
	m.hit = false
}

func (m *stallHistoryModel) failure(at time.Time) {
	m.checkedAt = at
	m.failed = true
	m.hit = false
}

func (m *stallHistoryModel) hitReading(at time.Time, hash string) {
	m.reading(at, hash)
	m.hit = true
}

func (m *stallHistoryModel) observation() db.ParkWatchObservation {
	var failure *assistantwire.TodoWaitWatchFailure
	if m.failed {
		failure = &assistantwire.TodoWaitWatchFailure{
			Code:    assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
			Message: "boom",
		}
	}
	return db.ParkWatchObservation{
		CheckedAt:    m.checkedAt,
		LastChangeAt: m.lastChange,
		Result:       proto.RoutineCheckResult{OutputHash: m.hash},
		Failure:      failure,
		Hit:          m.hit,
	}
}

func TestRapidWatchStallMatchesEventHistoryModel(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(obs db.ParkWatchObservation, parkAt time.Time, maxWait, stallAfter time.Duration, now time.Time) (stallDecision, bool) {
			t.Helper()
			got, ok := watchStall(parkAt, obs, maxWait, stallAfter, now)
			want, wantOK := specWatchStall(parkAt, obs, maxWait, stallAfter, now)
			if ok != wantOK {
				t.Fatalf("ok=%v want %v for obs=%+v maxWait=%s stallAfter=%s now=%s", ok, wantOK, obs, maxWait, stallAfter, now)
			}
			if !wantOK {
				if got != (stallDecision{}) {
					t.Fatalf("silent decision not zero: %+v", got)
				}
				return got, ok
			}
			if got.Kind != want.Kind || got.Key != want.Key || got.Elapsed != want.Elapsed ||
				got.Expected != want.Expected || !got.Since.Equal(want.Since) {
				t.Fatalf("decision=%+v want=%+v obs=%+v now=%s", got, want, obs, now)
			}
			if got.Kind != stallUnchanged && got.Kind != stallMaxWait {
				t.Fatalf("unexpected decision kind %q", got.Kind)
			}
			return got, ok
		}

		parkAt := rapidInstant(t, "park")
		maxWait := rapidBound(t, "max")
		stallAfter := rapidBound(t, "stall")
		m := stallHistoryModel{parkAt: parkAt, maxWait: maxWait, stallAfter: stallAfter}
		hashes := []string{"h0", "h1", "h2"}
		eventTime := parkAt.Add(-2 * time.Hour)
		n := rapid.IntRange(1, 5).Draw(t, "events")
		for i := 0; i < n; i++ {
			eventTime = eventTime.Add(rapid.SampledFrom([]time.Duration{
				0, time.Nanosecond, time.Microsecond, time.Second,
				30 * time.Minute, 90 * time.Minute, 4 * time.Hour,
			}).Draw(t, "delta"))
			hash := rapid.SampledFrom(hashes).Draw(t, "hash")
			switch rapid.IntRange(0, 2).Draw(t, "event_kind") {
			case 0:
				m.reading(eventTime, hash)
			case 1:
				m.failure(eventTime)
			default:
				m.hitReading(eventTime, hash)
			}
			obs := m.observation()
			candidates := []time.Time{
				eventTime,
				parkAt.Add(-time.Hour),
				parkAt.Add(-time.Nanosecond),
				parkAt.Add(time.Nanosecond),
				parkAt.Add(maxWait - time.Nanosecond),
				parkAt.Add(maxWait),
				parkAt.Add(maxWait + time.Nanosecond),
				eventTime.Add(-time.Hour),
				eventTime.Add(time.Hour),
			}
			if !m.lastChange.IsZero() {
				candidates = append(candidates,
					m.lastChange.Add(stallAfter-time.Nanosecond),
					m.lastChange.Add(stallAfter),
					m.lastChange.Add(stallAfter+time.Nanosecond),
					m.lastChange.Add(-time.Nanosecond),
					m.lastChange.Add(time.Nanosecond),
				)
			}
			if !m.checkedAt.IsZero() {
				candidates = append(candidates,
					m.checkedAt.Add(-time.Nanosecond),
					m.checkedAt,
					m.checkedAt.Add(time.Nanosecond),
				)
			}
			sort.Slice(candidates, func(i, j int) bool { return candidates[i].Before(candidates[j]) })

			prevFired, prevKind, prevKey := false, "", ""
			var prevSince time.Time
			for _, now := range candidates {
				got, ok := check(obs, parkAt, maxWait, stallAfter, now)
				if prevFired {
					if !ok {
						t.Fatalf("fired at an earlier instant and silent at a later one: obs=%+v now=%s", obs, now)
					}
					switch prevKind {
					case stallUnchanged:
						if got.Kind != stallUnchanged || got.Key != prevKey {
							t.Fatalf("unchanged decision did not stay stable: prev key %q, got %+v", prevKey, got)
						}
					case stallMaxWait:
						if got.Kind == stallMaxWait && (got.Key != prevKey || !got.Since.Equal(prevSince)) {
							t.Fatalf("max_wait decision changed while still max_wait: prev key %q since %s, got %+v", prevKey, prevSince, got)
						}
					}
				}
				prevFired, prevKind, prevKey, prevSince = ok, got.Kind, got.Key, got.Since
			}
		}

		base := rapidInstant(t, "mandatory_base")
		mandPark := base.Add(-5 * time.Hour)
		mandChange := base.Add(-2 * time.Hour)
		hash := rapid.SampledFrom([]string{"h0", "h1", "hash123456789012"}).Draw(t, "mandatory_hash")
		repeated := db.ParkWatchObservation{
			CheckedAt:    mandChange.Add(time.Minute),
			LastChangeAt: mandChange,
			Result:       proto.RoutineCheckResult{OutputHash: hash},
		}
		if d, ok := check(repeated, mandPark, 0, 90*time.Minute, mandChange.Add(90*time.Minute-time.Nanosecond)); ok {
			t.Fatalf("unchanged fired one nanosecond early: %+v", d)
		}
		d, ok := check(repeated, mandPark, 0, 90*time.Minute, mandChange.Add(90*time.Minute))
		if !ok || d.Kind != stallUnchanged || !d.Since.Equal(mandChange) || d.Elapsed != 90*time.Minute ||
			d.Expected != 90*time.Minute || d.Key != specUnchangedKey(mandPark, hash) {
			t.Fatalf("mandatory unchanged decision = %+v ok=%v", d, ok)
		}
		if d2, ok := check(repeated, mandPark, 0, 90*time.Minute, mandChange.Add(90*time.Minute+time.Nanosecond)); !ok || d2.Key != d.Key {
			t.Fatalf("unchanged key moved: %+v ok=%v", d2, ok)
		}

		firstReading := db.ParkWatchObservation{
			CheckedAt:    mandChange,
			LastChangeAt: mandChange,
			Result:       proto.RoutineCheckResult{OutputHash: hash},
		}
		if d, ok := check(firstReading, mandPark, time.Hour, 90*time.Minute, mandPark.Add(time.Hour-time.Nanosecond)); ok {
			t.Fatalf("max_wait fired one nanosecond early: %+v", d)
		}
		d, ok = check(firstReading, mandPark, time.Hour, 90*time.Minute, mandPark.Add(time.Hour))
		if !ok || d.Kind != stallMaxWait || !d.Since.Equal(mandPark) || d.Elapsed != time.Hour ||
			d.Expected != time.Hour || d.Key != specMaxWaitKey(mandPark) {
			t.Fatalf("mandatory max_wait decision = %+v ok=%v", d, ok)
		}

		hitObs := repeated
		hitObs.Hit = true
		if d, ok := check(hitObs, mandPark, time.Hour, 90*time.Minute, base); ok {
			t.Fatalf("hit observation fired: %+v", d)
		}
		failObs := repeated
		failObs.Failure = &assistantwire.TodoWaitWatchFailure{
			Code:    assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
			Message: "boom",
		}
		if d, ok := check(failObs, mandPark, time.Hour, 90*time.Minute, base); !ok || d.Kind != stallMaxWait {
			t.Fatalf("failing observation past max_wait = %+v ok=%v", d, ok)
		}
		freshObs := db.ParkWatchObservation{
			CheckedAt:    base.Add(-5 * time.Minute),
			LastChangeAt: base.Add(-5 * time.Minute),
			Result:       proto.RoutineCheckResult{OutputHash: hash},
		}
		if d, ok := check(freshObs, base.Add(-10*time.Minute), time.Hour, 90*time.Minute, base); ok {
			t.Fatalf("fresh observation fired: %+v", d)
		}

		// Precedence transition: max_wait fires first, then unchanged wins once its own bound passes.
		transPark := base.Add(-2 * time.Hour)
		transChange := base.Add(-30 * time.Minute)
		transObs := db.ParkWatchObservation{
			CheckedAt:    transChange.Add(time.Minute),
			LastChangeAt: transChange,
			Result:       proto.RoutineCheckResult{OutputHash: hash},
		}
		first, ok := check(transObs, transPark, time.Hour, 90*time.Minute, base)
		if !ok || first.Kind != stallMaxWait {
			t.Fatalf("mandatory transition should start with max_wait: %+v ok=%v", first, ok)
		}
		second, ok := check(transObs, transPark, time.Hour, 90*time.Minute, base.Add(2*time.Hour))
		if !ok || second.Kind != stallUnchanged || second.Key == first.Key || !second.Since.Equal(transChange) {
			t.Fatalf("mandatory transition should end with unchanged: first=%+v second=%+v ok=%v", first, second, ok)
		}
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidEvaluateMatchesDecisionAndDetailContract(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(cfg Settings, parkAt, until time.Time, watch db.ParkWatchCondition, observation *db.ParkWatchObservation, now time.Time) (Case, bool) {
			t.Helper()
			wantOK := specGuardOn(cfg)
			if wantOK && !until.IsZero() && !now.Before(until) {
				wantOK = false
			}
			var wantDec stallDecision
			if wantOK {
				maxWait, stallAfter := specBounds(cfg, watch)
				var obs db.ParkWatchObservation
				if observation != nil {
					obs = *observation
				}
				wantDec, wantOK = specWatchStall(parkAt, obs, maxWait, stallAfter, now)
			}
			got, ok := Evaluate(cfg, parkAt, until, watch, observation, now)
			if ok != wantOK {
				t.Fatalf("ok=%v want %v cfg=%+v watch=%+v parkAt=%s until=%s obs=%+v now=%s",
					ok, wantOK, cfg, watch, parkAt, until, observation, now)
			}
			if !wantOK {
				if got != (Case{}) {
					t.Fatalf("silent Evaluate returned %+v", got)
				}
				return got, ok
			}
			wantCause := CauseMaxWait
			if wantDec.Kind == stallUnchanged {
				wantCause = CauseUnchanged
			}
			if got.Cause != wantCause || got.Key != wantDec.Key || got.Elapsed != wantDec.Elapsed ||
				got.Expected != wantDec.Expected || !got.Since.Equal(wantDec.Since) {
				t.Fatalf("case=%+v want cause=%q decision=%+v", got, wantCause, wantDec)
			}
			if !IsCause(got.Cause) {
				t.Fatalf("cause %q is not recognized", got.Cause)
			}
			if got.Detail == "" || strings.Contains(got.Detail, "\n") || len([]rune(got.Detail)) > 600 {
				t.Fatalf("detail is empty, multiline or unbounded: %q", got.Detail)
			}
			if !strings.Contains(got.Detail, "Check the external job, repark with a longer bound, change the command, or stop the watch.") {
				t.Fatalf("detail lost the action guidance: %q", got.Detail)
			}
			if wantCause == CauseUnchanged {
				if !strings.Contains(got.Detail, "stayed unchanged for") || !strings.Contains(got.Detail, "(limit ") {
					t.Fatalf("unchanged detail wording changed: %q", got.Detail)
				}
			} else if !strings.Contains(got.Detail, "waited ") || !strings.Contains(got.Detail, "maximum wait of") {
				t.Fatalf("max_wait detail wording changed: %q", got.Detail)
			}
			if observation == nil {
				if strings.Contains(got.Detail, "Latest reading") || strings.Contains(got.Detail, "(checked ") {
					t.Fatalf("detail invented a reading without an observation: %q", got.Detail)
				}
				return got, ok
			}
			summary := specClipOneLine(observation.Result.Summary, 300)
			reason := specClipOneLine(observation.Result.Reason, 200)
			switch {
			case summary != "":
				if !strings.Contains(got.Detail, " Latest reading: "+summary) {
					t.Fatalf("detail missing clipped summary %q: %q", summary, got.Detail)
				}
			case reason != "":
				if !strings.Contains(got.Detail, " Latest reading: "+reason) {
					t.Fatalf("detail missing clipped reason %q: %q", reason, got.Detail)
				}
			default:
				if strings.Contains(got.Detail, "Latest reading") {
					t.Fatalf("detail invented a reading from blank text: %q", got.Detail)
				}
			}
			if !observation.CheckedAt.IsZero() {
				stamp := " (checked " + observation.CheckedAt.Format(time.RFC3339) + ")."
				if !strings.Contains(got.Detail, stamp) {
					t.Fatalf("detail missing checked stamp %q: %q", stamp, got.Detail)
				}
			} else if strings.Contains(got.Detail, "(checked ") {
				t.Fatalf("detail stamped an unset checked time: %q", got.Detail)
			}
			return got, ok
		}

		base := rapidInstant(t, "base")
		parkAt := base.Add(-5 * time.Hour)
		changeAt := base.Add(-2 * time.Hour)
		summaryObs := &db.ParkWatchObservation{
			CheckedAt:    changeAt.Add(time.Minute),
			LastChangeAt: changeAt,
			Result: proto.RoutineCheckResult{
				OutputHash: "hash",
				Summary:    "summary " + rapidText(t, "summary", 350),
				Reason:     "reason " + rapidText(t, "reason", 250),
			},
		}
		if got, ok := check(Settings{}, parkAt, time.Time{}, db.ParkWatchCondition{StallAfterS: 60, MaxWaitS: -1}, summaryObs, base); !ok || got.Cause != CauseUnchanged {
			t.Fatalf("mandatory summary unchanged = %+v ok=%v", got, ok)
		}
		reasonObs := &db.ParkWatchObservation{
			CheckedAt:    base.Add(-30 * time.Minute),
			LastChangeAt: base.Add(-30 * time.Minute),
			Result: proto.RoutineCheckResult{
				Summary: " \n\t ",
				Reason:  "reason " + rapidText(t, "fallback_reason", 250),
			},
		}
		if got, ok := check(Settings{}, parkAt, time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: -1}, reasonObs, base); !ok || got.Cause != CauseMaxWait {
			t.Fatalf("mandatory reason fallback = %+v ok=%v", got, ok)
		}
		zeroObs := &db.ParkWatchObservation{}
		if got, ok := check(Settings{}, parkAt, time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: -1}, zeroObs, base); !ok || got.Cause != CauseMaxWait {
			t.Fatalf("mandatory zero observation = %+v ok=%v", got, ok)
		}
		if got, ok := check(Settings{}, parkAt, time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: -1}, nil, base); !ok || got.Cause != CauseMaxWait {
			t.Fatalf("mandatory nil observation = %+v ok=%v", got, ok)
		}
		off := false
		if got, ok := check(Settings{stored{WatchStallGuard: &off}}, parkAt, time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600}, nil, base); ok || got != (Case{}) {
			t.Fatalf("mandatory guard off = %+v ok=%v", got, ok)
		}
		if got, ok := check(Settings{}, parkAt, base, db.ParkWatchCondition{MaxWaitS: 3600}, nil, base); ok || got != (Case{}) {
			t.Fatalf("mandatory until suppression = %+v ok=%v", got, ok)
		}
		hitObs := *summaryObs
		hitObs.Hit = true
		if got, ok := check(Settings{}, parkAt, time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 60}, &hitObs, base); ok {
			t.Fatalf("mandatory hit fired: %+v", got)
		}
		freshObs := &db.ParkWatchObservation{
			CheckedAt:    base.Add(-5 * time.Minute),
			LastChangeAt: base.Add(-5 * time.Minute),
			Result:       proto.RoutineCheckResult{OutputHash: "hash"},
		}
		if got, ok := check(Settings{}, base.Add(-10*time.Minute), time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 3600}, freshObs, base); ok {
			t.Fatalf("mandatory fresh fired: %+v", got)
		}
		if got, ok := check(Settings{}, parkAt, time.Time{}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 60}, summaryObs, base); !ok || got.Cause != CauseUnchanged {
			t.Fatalf("mandatory both-due precedence = %+v ok=%v", got, ok)
		}

		cfg := rapidSettings(t, "cfg")
		watch := rapidWatchCondition(t, "watch")
		randPark := rapidMaybeInstant(t, "park")
		randNow := rapidMaybeInstant(t, "now")
		until := time.Time{}
		if rapid.Bool().Draw(t, "has_until") {
			until = randNow.Add(time.Duration(rapid.SampledFrom([]int{-1, 0, 1}).Draw(t, "until_offset")) * time.Minute)
		}
		var observation *db.ParkWatchObservation
		switch rapid.IntRange(0, 2).Draw(t, "obs_mode") {
		case 0:
		case 1:
			observation = &db.ParkWatchObservation{}
		default:
			o := rapidObservation(t, "obs")
			observation = &o
		}
		check(cfg, randPark, until, watch, observation, randNow)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidEvaluateWatchAdmissionAndEquivalence(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(stopped bool, kind string, watch *db.ParkWatchCondition, cfg Settings, parkAt, until time.Time, observation *db.ParkWatchObservation, now time.Time) (Case, bool) {
			t.Helper()
			var want Case
			wantOK := false
			if !stopped && kind == "watch" && watch != nil {
				want, wantOK = Evaluate(cfg, parkAt, until, *watch, observation, now)
			}
			got, ok := EvaluateWatch(cfg, stopped, kind, watch, observation, parkAt, until, now)
			if ok != wantOK || got != want {
				t.Fatalf("EvaluateWatch=%+v ok=%v want %+v ok=%v stopped=%v kind=%q watch=%+v",
					got, ok, want, wantOK, stopped, kind, watch)
			}
			return got, ok
		}

		base := rapidInstant(t, "base")
		maxWaitWatch := db.ParkWatchCondition{MaxWaitS: 3600}
		if got, ok := check(false, "watch", &maxWaitWatch, Settings{}, base.Add(-5*time.Hour), time.Time{}, nil, base); !ok || got.Cause != CauseMaxWait {
			t.Fatalf("mandatory max_wait admission = %+v ok=%v", got, ok)
		}
		unchangedWatch := db.ParkWatchCondition{StallAfterS: 60, MaxWaitS: -1}
		changeAt := base.Add(-2 * time.Hour)
		unchangedObs := &db.ParkWatchObservation{
			CheckedAt:    changeAt.Add(time.Minute),
			LastChangeAt: changeAt,
			Result:       proto.RoutineCheckResult{OutputHash: "hash"},
		}
		if got, ok := check(false, "watch", &unchangedWatch, Settings{}, base.Add(-5*time.Hour), time.Time{}, unchangedObs, base); !ok || got.Cause != CauseUnchanged {
			t.Fatalf("mandatory unchanged admission = %+v ok=%v", got, ok)
		}
		freshWatch := db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 3600}
		freshObs := &db.ParkWatchObservation{
			CheckedAt:    base.Add(-5 * time.Minute),
			LastChangeAt: base.Add(-5 * time.Minute),
			Result:       proto.RoutineCheckResult{OutputHash: "hash"},
		}
		if _, ok := check(false, "watch", &freshWatch, Settings{}, base.Add(-10*time.Minute), time.Time{}, freshObs, base); ok {
			t.Fatal("mandatory fresh watch fired")
		}
		if _, ok := check(true, "watch", &maxWaitWatch, Settings{}, base.Add(-5*time.Hour), time.Time{}, nil, base); ok {
			t.Fatal("stopped watch admitted")
		}
		for _, kind := range []string{"http", "command", "Watch", "", " watch"} {
			if _, ok := check(false, kind, &maxWaitWatch, Settings{}, base.Add(-5*time.Hour), time.Time{}, nil, base); ok {
				t.Fatalf("kind %q admitted", kind)
			}
		}
		if _, ok := check(false, "watch", nil, Settings{}, base.Add(-5*time.Hour), time.Time{}, nil, base); ok {
			t.Fatal("nil watch admitted")
		}
		off := false
		if _, ok := check(false, "watch", &maxWaitWatch, Settings{stored{WatchStallGuard: &off}}, base.Add(-5*time.Hour), time.Time{}, nil, base); ok {
			t.Fatal("guard-off watch admitted")
		}
		if _, ok := check(false, "watch", &maxWaitWatch, Settings{}, base.Add(-5*time.Hour), base, nil, base); ok {
			t.Fatal("until-reached watch admitted")
		}

		cfg := rapidSettings(t, "cfg")
		stopped := rapid.Bool().Draw(t, "stopped")
		kind := rapid.SampledFrom([]string{"watch", "watch", "watch", "http", "command", "Watch", ""}).Draw(t, "kind")
		var watch *db.ParkWatchCondition
		if rapid.Bool().Draw(t, "has_watch") {
			w := rapidWatchCondition(t, "watch")
			watch = &w
		}
		parkAt := rapidMaybeInstant(t, "park")
		until := rapidMaybeInstant(t, "until")
		now := rapidMaybeInstant(t, "now")
		var observation *db.ParkWatchObservation
		if rapid.Bool().Draw(t, "has_obs") {
			o := rapidObservation(t, "obs")
			observation = &o
		}
		check(stopped, kind, watch, cfg, parkAt, until, observation, now)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidHashPrefixAndKeyFormatting(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		checkHash := func(hash, want string) {
			t.Helper()
			got := hashPrefix(hash)
			if got != want {
				t.Fatalf("hashPrefix(%q)=%q want %q", hash, got, want)
			}
			if got == "" || len(got) > 12 {
				t.Fatalf("hashPrefix(%q)=%q violates key segment bounds", hash, got)
			}
			if specHashPrefix(hash) != want {
				t.Fatalf("specHashPrefix(%q)=%q want %q", hash, specHashPrefix(hash), want)
			}
		}

		checkHash("", "nohash")
		checkHash(" \t\n ", "nohash")
		checkHash("abc", "abc")
		checkHash(" abc ", "abc")
		checkHash("123456789012", "123456789012")
		checkHash("1234567890123", "123456789012")
		checkHash("  1234567890123  ", "123456789012")
		checkHash("abc def", "abc def")
		hash := rapid.StringOfN(rapid.SampledFrom([]rune("abcXYZ019 _-\t")), 0, 30, 30).Draw(t, "hash")
		checkHash(hash, specHashPrefix(hash))

		parkAt := rapidInstant(t, "park")
		sameMicrosecond := parkAt.Add(time.Duration(999-parkAt.Nanosecond()%1000) * time.Nanosecond)
		changeAt := rapidInstant(t, "change")
		checkedAt := changeAt.Add(time.Nanosecond)
		stallAfter := rapid.SampledFrom([]time.Duration{time.Nanosecond, time.Second, 90 * time.Minute}).Draw(t, "stall")
		now := changeAt.Add(stallAfter)
		obs := db.ParkWatchObservation{
			CheckedAt:    checkedAt,
			LastChangeAt: changeAt,
			Result:       proto.RoutineCheckResult{OutputHash: hash},
		}
		decision, ok := watchStall(parkAt, obs, 0, stallAfter, now)
		if !ok || decision.Kind != stallUnchanged {
			t.Fatalf("expected unchanged decision at bound: %+v ok=%v", decision, ok)
		}
		if want := specUnchangedKey(parkAt, hash); decision.Key != want {
			t.Fatalf("unchanged key=%q want %q", decision.Key, want)
		}
		if sameMicrosecond.Sub(parkAt) >= 0 && sameMicrosecond.Nanosecond()/1000 == parkAt.Nanosecond()/1000 {
			decision2, ok2 := watchStall(sameMicrosecond, obs, 0, stallAfter, now)
			if !ok2 || decision2.Key != decision.Key {
				t.Fatalf("same microsecond park instant changed key: %q vs %q", decision2.Key, decision.Key)
			}
		}
		firstReading := db.ParkWatchObservation{
			CheckedAt:    changeAt,
			LastChangeAt: changeAt,
			Result:       proto.RoutineCheckResult{OutputHash: hash},
		}
		maxDecision, maxOK := watchStall(parkAt, firstReading, time.Minute, 0, parkAt.Add(time.Minute))
		if !maxOK || maxDecision.Kind != stallMaxWait {
			t.Fatalf("expected max_wait decision at bound: %+v ok=%v", maxDecision, maxOK)
		}
		if want := specMaxWaitKey(parkAt); maxDecision.Key != want {
			t.Fatalf("max_wait key=%q want %q", maxDecision.Key, want)
		}
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidWatchStallMonotonicInTime(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(parkAt time.Time, maxWait, stallAfter time.Duration, obs db.ParkWatchObservation, base, later time.Time) (stallDecision, bool, stallDecision, bool) {
			t.Helper()
			before, beforeOK := watchStall(parkAt, obs, maxWait, stallAfter, base)
			again, againOK := watchStall(parkAt, obs, maxWait, stallAfter, base)
			if before != again || beforeOK != againOK {
				t.Fatalf("same inputs returned different decisions: %+v/%v vs %+v/%v", before, beforeOK, again, againOK)
			}
			after, afterOK := watchStall(parkAt, obs, maxWait, stallAfter, later)
			if beforeOK && !afterOK {
				t.Fatalf("decision disappeared as time advanced: before=%+v later=%+v", before, after)
			}
			switch {
			case !beforeOK:
				if afterOK {
					switch after.Kind {
					case stallMaxWait:
						if after.Key != specMaxWaitKey(parkAt) || !after.Since.Equal(parkAt) {
							t.Fatalf("later max_wait lost its anchor: %+v", after)
						}
					case stallUnchanged:
						wantKey := specUnchangedKey(parkAt, obs.Result.OutputHash)
						if after.Key != wantKey || !after.Since.Equal(obs.LastChangeAt) {
							t.Fatalf("later unchanged lost its anchor: %+v", after)
						}
					default:
						t.Fatalf("silent decision later became %+v", after)
					}
				}
			case before.Kind == stallUnchanged:
				if after.Kind != stallUnchanged || after.Key != before.Key || !after.Since.Equal(before.Since) {
					t.Fatalf("unchanged decision changed with time: before=%+v after=%+v", before, after)
				}
				if after.Elapsed < before.Elapsed {
					t.Fatalf("elapsed went backwards: before=%s after=%s", before.Elapsed, after.Elapsed)
				}
			case before.Kind == stallMaxWait:
				switch after.Kind {
				case stallMaxWait:
					if after.Key != before.Key || !after.Since.Equal(before.Since) || after.Expected != before.Expected {
						t.Fatalf("max_wait decision changed with time: before=%+v after=%+v", before, after)
					}
				case stallUnchanged:
					wantKey := specUnchangedKey(parkAt, obs.Result.OutputHash)
					if after.Key != wantKey || !after.Since.Equal(obs.LastChangeAt) {
						t.Fatalf("switch to unchanged lost its anchor: %+v", after)
					}
				default:
					t.Fatalf("unexpected later decision kind %q", after.Kind)
				}
			default:
				t.Fatalf("unexpected decision kind %q", before.Kind)
			}
			return before, beforeOK, after, afterOK
		}

		base := rapidInstant(t, "base")
		changeAt := base.Add(-2 * time.Hour)
		repeated := db.ParkWatchObservation{
			CheckedAt:    changeAt.Add(time.Minute),
			LastChangeAt: changeAt,
			Result:       proto.RoutineCheckResult{OutputHash: "hash1234567890"},
		}
		if b, bok, a, aok := check(base.Add(-6*time.Hour), time.Hour, 90*time.Minute, repeated, base, base.Add(time.Hour)); !bok || !aok ||
			b.Kind != stallUnchanged || a.Kind != stallUnchanged || a.Key != b.Key {
			t.Fatalf("mandatory unchanged monotonic = %+v/%v -> %+v/%v", b, bok, a, aok)
		}
		firstReading := db.ParkWatchObservation{
			CheckedAt:    base.Add(-30 * time.Minute),
			LastChangeAt: base.Add(-30 * time.Minute),
			Result:       proto.RoutineCheckResult{OutputHash: "hash1234567890"},
		}
		if b, bok, a, aok := check(base.Add(-6*time.Hour), time.Hour, 24*time.Hour, firstReading, base, base.Add(time.Minute)); !bok || !aok ||
			b.Kind != stallMaxWait || a.Kind != stallMaxWait || a.Key != b.Key {
			t.Fatalf("mandatory max_wait monotonic = %+v/%v -> %+v/%v", b, bok, a, aok)
		}
		freshObs := db.ParkWatchObservation{
			CheckedAt:    base.Add(-5 * time.Minute),
			LastChangeAt: base.Add(-5 * time.Minute),
			Result:       proto.RoutineCheckResult{OutputHash: "hash1234567890"},
		}
		if b, bok, a, aok := check(base.Add(-10*time.Minute), 4*time.Hour, 90*time.Minute, freshObs, base, base.Add(4*time.Hour)); bok || !aok ||
			a.Kind != stallMaxWait {
			t.Fatalf("mandatory crossing = %+v/%v -> %+v/%v", b, bok, a, aok)
		}
		hitObs := repeated
		hitObs.Hit = true
		if b, bok, a, aok := check(base.Add(-6*time.Hour), time.Minute, time.Minute, hitObs, base, base.Add(time.Hour)); bok || aok {
			t.Fatalf("mandatory hit fired: %+v/%v -> %+v/%v", b, bok, a, aok)
		}
		transPark := base.Add(-2 * time.Hour)
		transChange := base.Add(-30 * time.Minute)
		transObs := db.ParkWatchObservation{
			CheckedAt:    transChange.Add(time.Minute),
			LastChangeAt: transChange,
			Result:       proto.RoutineCheckResult{OutputHash: "hash1234567890"},
		}
		if b, bok, a, aok := check(transPark, time.Hour, 90*time.Minute, transObs, base, base.Add(2*time.Hour)); !bok || !aok ||
			b.Kind != stallMaxWait || a.Kind != stallUnchanged || !a.Since.Equal(transChange) {
			t.Fatalf("mandatory max_wait to unchanged = %+v/%v -> %+v/%v", b, bok, a, aok)
		}

		randPark := base.Add(-5 * time.Hour)
		maxWait := rapid.SampledFrom([]time.Duration{0, time.Hour, 4 * time.Hour}).Draw(t, "max")
		stallAfter := rapid.SampledFrom([]time.Duration{0, 90 * time.Minute}).Draw(t, "stall")
		obs := rapidObservation(t, "obs")
		later := base.Add(rapid.SampledFrom([]time.Duration{
			0, time.Nanosecond, time.Second, time.Minute, time.Hour, 4 * time.Hour, 24 * time.Hour,
		}).Draw(t, "delta"))
		check(randPark, maxWait, stallAfter, obs, base, later)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}
