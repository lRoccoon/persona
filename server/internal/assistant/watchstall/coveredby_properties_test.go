package watchstall

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

func TestRapidContinuousParkStartMatchesStateMachine(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(steps []ParkStep) time.Time {
			t.Helper()
			var want time.Time
			for _, s := range steps {
				if s.parked {
					if want.IsZero() {
						want = s.at
					}
				} else {
					want = time.Time{}
				}
			}
			got := ContinuousParkStart(steps)
			if !got.Equal(want) {
				t.Fatalf("ContinuousParkStart(%+v)=%s want %s", steps, got, want)
			}
			if len(steps) == 0 || !steps[len(steps)-1].parked {
				if !got.IsZero() {
					t.Fatalf("chain not ending parked must yield zero, got %s", got)
				}
				return got
			}
			runStart := len(steps)
			for runStart > 0 && steps[runStart-1].parked {
				runStart--
			}
			if !got.Equal(steps[runStart].at) {
				t.Fatalf("trailing parked run starts at %s, got %s", steps[runStart].at, got)
			}
			return got
		}

		base := rapidInstant(t, "base")
		if got := check(nil); !got.IsZero() {
			t.Fatalf("nil chain = %s", got)
		}
		if got := check([]ParkStep{NewParkStep(base, true)}); !got.Equal(base) {
			t.Fatalf("single parked step = %s, want %s", got, base)
		}
		allParked := []ParkStep{
			NewParkStep(base.Add(-2*time.Hour), true),
			NewParkStep(base.Add(-time.Hour), true),
			NewParkStep(base, true),
		}
		if got := check(allParked); !got.Equal(base.Add(-2 * time.Hour)) {
			t.Fatalf("all parked start = %s, want %s", got, base.Add(-2*time.Hour))
		}
		trailing := []ParkStep{
			NewParkStep(base.Add(-3*time.Hour), true),
			NewParkStep(base.Add(-2*time.Hour), false),
			NewParkStep(base.Add(-time.Hour), true),
			NewParkStep(base, true),
		}
		if got := check(trailing); !got.Equal(base.Add(-time.Hour)) {
			t.Fatalf("trailing run start = %s, want %s", got, base.Add(-time.Hour))
		}
		if got := check([]ParkStep{NewParkStep(base, true), NewParkStep(base.Add(time.Hour), false)}); !got.IsZero() {
			t.Fatalf("non-parked latest = %s", got)
		}
		if got := check([]ParkStep{
			NewParkStep(base, false),
			NewParkStep(base, true),
			NewParkStep(base, true),
		}); !got.Equal(base) {
			t.Fatalf("same instant run = %s, want %s", got, base)
		}

		n := rapid.IntRange(0, 8).Draw(t, "steps")
		at := base
		steps := make([]ParkStep, 0, n)
		for i := 0; i < n; i++ {
			at = at.Add(time.Duration(rapid.Int64Range(0, 3_600_000_000_000).Draw(t, "gap_ns")))
			steps = append(steps, NewParkStep(at, rapid.Bool().Draw(t, "parked")))
			if got, want := steps[i].At(), at; !got.Equal(want) || steps[i].Parked() != steps[i].parked {
				t.Fatalf("ParkStep accessors lost values: %+v", steps[i])
			}
		}
		check(steps)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidHealthFireMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(sc healthScenario) (bool, string, time.Time) {
			t.Helper()
			idleSince, parkAt, now := sc.idleSince, sc.parkAt, sc.now
			parked, terminal, after := sc.parked, sc.terminal, sc.after
			effectiveAfter := after
			if effectiveAfter <= 0 {
				effectiveAfter = DefaultHealthAfter
			}
			gotFire, gotReason, gotEpisode := HealthFire(idleSince, parkAt, now, parked, terminal, after)
			wantFire, wantReason, wantEpisode := specHealthFire(idleSince, parkAt, now, parked, terminal, after)
			if gotFire != wantFire || gotReason != wantReason {
				t.Fatalf("HealthFire=%v/%q want %v/%q idle=%s park=%s now=%s parked=%v terminal=%v after=%s",
					gotFire, gotReason, wantFire, wantReason, idleSince, parkAt, now, parked, terminal, after)
			}
			if wantFire && !gotEpisode.Equal(wantEpisode) {
				t.Fatalf("episode=%s want %s", gotEpisode, wantEpisode)
			}
			if terminal && (gotFire || gotReason != "" || !gotEpisode.IsZero()) {
				t.Fatalf("terminal target must stay silent: %v/%q/%s", gotFire, gotReason, gotEpisode)
			}
			if now.IsZero() && (gotFire || gotReason != "" || !gotEpisode.IsZero()) {
				t.Fatalf("zero now must stay silent: %v/%q/%s", gotFire, gotReason, gotEpisode)
			}
			switch {
			case gotFire && gotReason == ReasonLongPark:
				if !parked || parkAt.IsZero() || now.Before(parkAt.Add(effectiveAfter)) || !gotEpisode.Equal(parkAt) {
					t.Fatalf("long_park anchor violated: parked=%v parkAt=%s now=%s after=%s episode=%s",
						parked, parkAt, now, effectiveAfter, gotEpisode)
				}
			case gotFire && gotReason == ReasonNoProgress:
				if idleSince.IsZero() || now.Before(idleSince.Add(effectiveAfter)) || !gotEpisode.Equal(idleSince) {
					t.Fatalf("no_progress anchor violated: idle=%s now=%s after=%s episode=%s",
						idleSince, now, effectiveAfter, gotEpisode)
				}
				if parked && !parkAt.IsZero() && !now.Before(parkAt.Add(effectiveAfter)) {
					t.Fatalf("long park should have outranked no_progress: parkAt=%s now=%s after=%s", parkAt, now, effectiveAfter)
				}
			case !gotFire && !terminal && !now.IsZero():
				if parked && !parkAt.IsZero() && !now.Before(parkAt.Add(effectiveAfter)) {
					t.Fatalf("silent despite a long park: parkAt=%s now=%s after=%s", parkAt, now, effectiveAfter)
				}
				if !idleSince.IsZero() && !now.Before(idleSince.Add(effectiveAfter)) {
					t.Fatalf("silent despite an old idle baseline: idle=%s now=%s after=%s", idleSince, now, effectiveAfter)
				}
			}
			if after <= 0 {
				f2, r2, e2 := HealthFire(idleSince, parkAt, now, parked, terminal, DefaultHealthAfter)
				if f2 != gotFire || r2 != gotReason || !e2.Equal(gotEpisode) {
					t.Fatalf("non-positive after did not default: (%v,%q,%s) vs (%v,%q,%s)",
						gotFire, gotReason, gotEpisode, f2, r2, e2)
				}
			}
			if !now.IsZero() && gotFire {
				later := now.Add(rapid.SampledFrom([]time.Duration{
					0, time.Nanosecond, time.Second, time.Minute, time.Hour, 24 * time.Hour,
				}).Draw(t, "delta"))
				f2, r2, e2 := HealthFire(idleSince, parkAt, now, parked, terminal, after)
				if f2 != gotFire || r2 != gotReason || !e2.Equal(gotEpisode) {
					t.Fatalf("repeat call is not deterministic: (%v,%q,%s) vs (%v,%q,%s)",
						gotFire, gotReason, gotEpisode, f2, r2, e2)
				}
				laterFire, laterReason, laterEpisode := HealthFire(idleSince, parkAt, later, parked, terminal, after)
				if !laterFire {
					t.Fatalf("fire disappeared at later time: now=%s later=%s", now, later)
				}
				switch gotReason {
				case ReasonLongPark:
					if laterReason != ReasonLongPark || !laterEpisode.Equal(gotEpisode) {
						t.Fatalf("long_park changed later: %q/%s vs %q/%s", gotReason, gotEpisode, laterReason, laterEpisode)
					}
				case ReasonNoProgress:
					if !parked && (laterReason != ReasonNoProgress || !laterEpisode.Equal(gotEpisode)) {
						t.Fatalf("non-parked no_progress changed later: %q/%s vs %q/%s", gotReason, gotEpisode, laterReason, laterEpisode)
					}
				}
			}
			return gotFire, gotReason, gotEpisode
		}

		base := rapidInstant(t, "base")
		const after = 4 * time.Hour
		if f, r, e := check(healthScenario{idleSince: base.Add(-10 * time.Minute), parkAt: base.Add(-5 * time.Hour), now: base, parked: true, after: after}); !f || r != ReasonLongPark || !e.Equal(base.Add(-5*time.Hour)) {
			t.Fatalf("mandatory long park = %v/%q/%s", f, r, e)
		}
		if f, r, e := check(healthScenario{idleSince: base.Add(-5 * time.Hour), parkAt: base.Add(-10 * time.Hour), now: base, after: after}); !f || r != ReasonNoProgress || !e.Equal(base.Add(-5*time.Hour)) {
			t.Fatalf("mandatory no_progress = %v/%q/%s", f, r, e)
		}
		if f, r, e := check(healthScenario{idleSince: base.Add(-5 * time.Hour), parkAt: base.Add(-30 * time.Minute), now: base, parked: true, after: after}); !f || r != ReasonNoProgress || !e.Equal(base.Add(-5*time.Hour)) {
			t.Fatalf("mandatory recent park old idle = %v/%q/%s", f, r, e)
		}
		if f, r, _ := check(healthScenario{idleSince: base.Add(-30 * time.Minute), now: base, after: after}); f || r != "" {
			t.Fatalf("mandatory fresh target fired: %v/%q", f, r)
		}
		if f, r, e := check(healthScenario{idleSince: base.Add(-10 * time.Hour), parkAt: base.Add(-10 * time.Hour), now: base, parked: true, terminal: true, after: after}); f || r != "" || !e.IsZero() {
			t.Fatalf("mandatory terminal fired: %v/%q/%s", f, r, e)
		}
		if f, r, e := check(healthScenario{now: time.Time{}, after: after}); f || r != "" || !e.IsZero() {
			t.Fatalf("mandatory zero now fired: %v/%q/%s", f, r, e)
		}
		if f, r, _ := check(healthScenario{idleSince: base.Add(-5 * time.Hour), now: base, after: 0}); !f || r != ReasonNoProgress {
			t.Fatalf("mandatory default after = %v/%q", f, r)
		}

		check(rapidHealthScenario(t, "health"))
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidEpisodeAndMarkerKeyGrammar(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		episode := rapidInstant(t, "episode")
		generation := rapidID(t, "generation")
		wantEpisodeKey := "health@" + specStamp(episode)
		if got := EpisodeKey(episode); got != wantEpisodeKey {
			t.Fatalf("EpisodeKey=%q want %q", got, wantEpisodeKey)
		}
		if got := EpisodeKey(episode.In(time.FixedZone("UTC+8", 8*3600))); got != wantEpisodeKey {
			t.Fatalf("EpisodeKey must normalize zones: %q want %q", got, wantEpisodeKey)
		}
		truncated := episode.Truncate(time.Microsecond)
		if got := EpisodeKey(truncated.Add(time.Nanosecond)); got != EpisodeKey(truncated) {
			t.Fatalf("sub-microsecond difference changed EpisodeKey: %q vs %q", got, EpisodeKey(truncated))
		}
		if EpisodeKey(episode.Add(time.Microsecond)) == EpisodeKey(episode) {
			t.Fatalf("a full microsecond step did not change EpisodeKey: %q", EpisodeKey(episode))
		}
		if got := EpisodeKey(time.Time{}); got != "health@0001-01-01T00:00:00Z" {
			t.Fatalf("zero time key = %q", got)
		}

		check := func(target, source string) {
			t.Helper()
			key := MarkerKey(target, source, episode)
			wantKey := specMarkerKey(target, source, episode)
			if key != wantKey {
				t.Fatalf("MarkerKey=%q want %q", key, wantKey)
			}
			if got := EpisodeFromMarkerKey(key); got != wantEpisodeKey {
				t.Fatalf("EpisodeFromMarkerKey(%q)=%q want %q", key, got, wantEpisodeKey)
			}
			trimmedTarget, trimmedSource := strings.TrimSpace(target), strings.TrimSpace(source)
			legacy := "covered_by_health:" + trimmedTarget + ":source:" + trimmedSource
			if got := EpisodeFromMarkerKey(legacy); got != "" {
				t.Fatalf("legacy marker key must yield empty episode, got %q", got)
			}
			terminal := TerminalMarkerKey(target, generation, source)
			if want := "covered_by:" + target + ":" + generation + ":source:" + source; terminal != want {
				t.Fatalf("TerminalMarkerKey=%q want %q", terminal, want)
			}
			if got := EpisodeFromMarkerKey(terminal); got != "" {
				t.Fatalf("terminal marker key must yield empty episode, got %q", got)
			}
			if got := EpisodeFromMarkerKey("covered_by_health:" + trimmedTarget + ":" + trimmedSource); got != "" {
				t.Fatalf("key without episode prefix must yield empty, got %q", got)
			}
		}

		check(" "+rapidID(t, "padded_target")+" ", "\t"+rapidID(t, "padded_source")+"\n")
		check(rapidID(t, "plain_target"), rapidID(t, "plain_source"))
		check(rapidSpacedID(t, "target"), rapidSpacedID(t, "source"))
		if MarkerKey("  t  ", " s ", episode) != specMarkerKey("  t  ", " s ", episode) {
			t.Fatal("MarkerKey did not trim spaced ids")
		}
		if MarkerKey("t", "s1", episode) == MarkerKey("t", "s2", episode) ||
			MarkerKey("t1", "s", episode) == MarkerKey("t2", "s", episode) {
			t.Fatal("distinct ids must produce distinct marker keys")
		}
		if got := MarkerKey("", "", episode); got != "covered_by_health::"+wantEpisodeKey+":source:" {
			t.Fatalf("empty ids MarkerKey = %q", got)
		}
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidPlansForSourcesMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(targetID string, sc healthScenario, sourceIDs []string, useNil bool, mask []bool) []Plan {
			t.Helper()
			idleSince, parkAt, now := sc.idleSince, sc.parkAt, sc.now
			parked, terminal, after := sc.parked, sc.terminal, sc.after
			wantFire, wantReason, wantEpisode := specHealthFire(idleSince, parkAt, now, parked, terminal, after)
			recordedKeys := map[string]bool{}
			if wantFire && !useNil {
				for i, sourceID := range sourceIDs {
					if i < len(mask) && mask[i] {
						recordedKeys[specMarkerKey(targetID, sourceID, wantEpisode)] = true
					}
				}
			}
			calls := 0
			var recorded func(string) bool
			if !useNil {
				recorded = func(key string) bool {
					calls++
					return recordedKeys[key]
				}
			}
			plans := PlansForSources(targetID, idleSince, parkAt, now, parked, terminal, sourceIDs, recorded, after)
			if !wantFire {
				if len(plans) != 0 || calls != 0 {
					t.Fatalf("silent target produced %d plans and %d recorded calls", len(plans), calls)
				}
				return plans
			}
			if calls > len(sourceIDs) {
				t.Fatalf("recorded called %d times for %d sources", calls, len(sourceIDs))
			}
			wantHours := specAgeHours(wantEpisode, now)
			if wantHours < 1 {
				t.Fatalf("spec age hours below floor: %d", wantHours)
			}
			var wantPlans []Plan
			for _, sourceID := range sourceIDs {
				key := specMarkerKey(targetID, sourceID, wantEpisode)
				if !useNil && recordedKeys[key] {
					continue
				}
				wantPlans = append(wantPlans, NewPlan(sourceID, key, wantReason, wantHours))
			}
			if len(plans) != len(wantPlans) {
				t.Fatalf("plans=%d want %d (target=%q sources=%v recorded=%v)", len(plans), len(wantPlans), targetID, sourceIDs, recordedKeys)
			}
			for i, plan := range plans {
				want := wantPlans[i]
				if plan.SourceID() != want.SourceID() || plan.Key() != want.Key() ||
					plan.Reason() != want.Reason() || plan.Hours() != want.Hours() {
					t.Fatalf("plan[%d]=%+v want %+v", i, plan, want)
				}
			}
			afterRecording := make(map[string]bool, len(recordedKeys)+len(plans))
			for k, v := range recordedKeys {
				afterRecording[k] = v
			}
			for _, plan := range plans {
				afterRecording[plan.Key()] = true
			}
			again := PlansForSources(targetID, idleSince, parkAt, now, parked, terminal, sourceIDs,
				func(key string) bool { return afterRecording[key] }, after)
			if len(again) != 0 {
				t.Fatalf("second pass after recording markers planned %d revisits", len(again))
			}
			return plans
		}

		base := rapidInstant(t, "base")
		target := rapidID(t, "target")
		longPark := healthScenario{
			idleSince: base.Add(-10 * time.Minute), parkAt: base.Add(-5 * time.Hour),
			now: base, parked: true, after: DefaultHealthAfter,
		}
		if plans := check(target, longPark, []string{"s1", "s2"}, true, nil); len(plans) != 2 ||
			plans[0].SourceID() != "s1" || plans[1].SourceID() != "s2" ||
			plans[0].Reason() != ReasonLongPark || plans[0].Hours() != 5 {
			t.Fatalf("mandatory long park plans = %+v", plans)
		}
		noProgress := healthScenario{
			idleSince: base.Add(-5 * time.Hour), parkAt: base.Add(-10 * time.Hour),
			now: base, after: DefaultHealthAfter,
		}
		if plans := check(target, noProgress, []string{"s1"}, true, nil); len(plans) != 1 ||
			plans[0].Reason() != ReasonNoProgress || plans[0].Hours() != 5 {
			t.Fatalf("mandatory no_progress plans = %+v", plans)
		}
		if plans := check(target, longPark, []string{"s1", "s2"}, false, []bool{true, false}); len(plans) != 1 ||
			plans[0].SourceID() != "s2" {
			t.Fatalf("mandatory filtered plans = %+v", plans)
		}
		fresh := healthScenario{idleSince: base.Add(-10 * time.Minute), now: base, after: DefaultHealthAfter}
		if plans := check(target, fresh, []string{"s1"}, false, []bool{false}); len(plans) != 0 {
			t.Fatalf("mandatory fresh plans = %+v", plans)
		}
		if plans := check(target, healthScenario{idleSince: base.Add(-10 * time.Hour), parkAt: base.Add(-10 * time.Hour), now: base, parked: true, terminal: true, after: DefaultHealthAfter}, []string{"s1"}, true, nil); len(plans) != 0 {
			t.Fatalf("mandatory terminal plans = %+v", plans)
		}

		sc := rapidHealthScenario(t, "plan")
		sources := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) string { return rapidID(t, "source") }), 0, 5).Draw(t, "sources")
		mask := rapid.SliceOfN(rapid.Bool(), len(sources), len(sources)).Draw(t, "mask")
		useNil := rapid.Bool().Draw(t, "nil_recorder")
		check(rapidID(t, "target"), sc, sources, useNil, mask)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidHealthDeliveryMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(reason string, storedHours int, storedKey string, idle, park, now time.Time, parked, terminal bool) (string, int, bool) {
			t.Helper()
			gotReason, gotHours, gotValid := HealthDelivery(reason, storedHours, storedKey, idle, park, parked, terminal, now)
			wantReason, wantHours, wantValid := specHealthDelivery(reason, storedHours, storedKey, idle, park, parked, terminal, now)
			if gotValid != wantValid || gotReason != wantReason || gotHours != wantHours {
				t.Fatalf("HealthDelivery=(%q,%d,%v) want (%q,%d,%v) storedKey=%q now=%s",
					gotReason, gotHours, gotValid, wantReason, wantHours, wantValid, storedKey, now)
			}
			if !gotValid {
				if gotReason != "" || gotHours != 0 {
					t.Fatalf("invalid delivery returned %q/%d", gotReason, gotHours)
				}
				return gotReason, gotHours, gotValid
			}
			if gotReason != ReasonLongPark && gotReason != ReasonNoProgress {
				t.Fatalf("valid delivery has unknown reason %q", gotReason)
			}
			if gotHours < 1 {
				t.Fatalf("valid delivery hours below floor: %d", gotHours)
			}
			r2, h2, v2 := HealthDelivery(reason, storedHours+13, storedKey, idle, park, parked, terminal, now)
			if r2 != gotReason || h2 != gotHours || v2 != gotValid {
				t.Fatalf("stored hours changed delivery result: (%q,%d,%v) vs (%q,%d,%v)",
					gotReason, gotHours, gotValid, r2, h2, v2)
			}
			return gotReason, gotHours, gotValid
		}

		base := rapidInstant(t, "base")
		reason := rapid.SampledFrom([]string{"", ReasonLongPark, ReasonNoProgress, "other"}).Draw(t, "reason")
		storedHours := rapid.IntRange(-10, 100).Draw(t, "stored_hours")
		parkAt := base.Add(-5 * time.Hour)
		if r, h, ok := check(reason, storedHours, EpisodeKey(parkAt), base.Add(-10*time.Minute), parkAt, base, true, false); !ok || r != ReasonLongPark || h != 5 {
			t.Fatalf("mandatory long park delivery = %q/%d/%v", r, h, ok)
		}
		idle := base.Add(-5 * time.Hour)
		if r, h, ok := check(reason, storedHours, EpisodeKey(idle), idle, base.Add(-10*time.Hour), base, false, false); !ok || r != ReasonNoProgress || h != 5 {
			t.Fatalf("mandatory no_progress delivery = %q/%d/%v", r, h, ok)
		}
		if r, h, ok := check(reason, storedHours, "", idle, base.Add(-10*time.Hour), base, false, false); !ok || r != ReasonNoProgress || h != 5 {
			t.Fatalf("mandatory legacy delivery = %q/%d/%v", r, h, ok)
		}
		if _, _, ok := check(reason, storedHours, EpisodeKey(base.Add(-10*time.Hour)), base.Add(-10*time.Hour), base.Add(-10*time.Hour), base, true, true); ok {
			t.Fatal("mandatory terminal delivery must drop")
		}
		if _, _, ok := check(reason, storedHours, "", idle, time.Time{}, time.Time{}, false, false); ok {
			t.Fatal("mandatory zero-now delivery must drop")
		}
		if _, _, ok := check(reason, storedHours, "", base.Add(-10*time.Minute), time.Time{}, base, false, false); ok {
			t.Fatal("mandatory fresh delivery must drop")
		}
		if _, _, ok := check(reason, storedHours, EpisodeKey(idle.Add(time.Microsecond)), idle, time.Time{}, base, false, false); ok {
			t.Fatal("mandatory mismatched episode delivery must drop")
		}

		sc := rapidHealthScenario(t, "delivery")
		var storedKey string
		switch rapid.IntRange(0, 3).Draw(t, "stored_mode") {
		case 1:
			storedKey = EpisodeKey(sc.now.Add(-5 * time.Hour))
		case 2:
			storedKey = EpisodeKey(sc.now.Add(-5*time.Hour + time.Microsecond))
		case 3:
			storedKey = "health@bogus"
		}
		check(reason, storedHours, storedKey, sc.idleSince, sc.parkAt, sc.now, sc.parked, sc.terminal)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidEntryForSignalRoutingMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		lang := rapid.SampledFrom([]string{"English", "Simplified Chinese"}).Draw(t, "lang")
		sourceID := rapidID(t, "source_id")
		sourceTitle := rapidText(t, "source_title", 20)
		targetID := rapidID(t, "target_id")
		targetTitle := rapidText(t, "target_title", 20)
		doneWhen := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) string { return rapidID(t, "done_when") }), 0, 2).Draw(t, "done_when")
		link := rapid.SampledFrom([]string{"", "https://example.test/todo_src"}).Draw(t, "link")
		quiet := rapid.Bool().Draw(t, "quiet")

		check := func(healthReason string, healthHours int, storedKey string, idle, park, now time.Time, parked, terminal bool, outcome string) (prompts.SuperviseEntry, bool, bool) {
			t.Helper()
			got, ok, retry := EntryForSignal(lang, sourceID, sourceTitle, targetID, targetTitle,
				healthReason, healthHours, storedKey, idle, park, parked, terminal,
				outcome, doneWhen, link, quiet, now)
			var (
				wantEntry prompts.SuperviseEntry
				wantOK    bool
				wantRetry bool
			)
			if healthReason != "" {
				wantReason, wantHours, valid := specHealthDelivery(healthReason, healthHours, storedKey,
					idle, park, parked, terminal, now)
				if valid {
					wantOK = true
					wantEntry = HealthEntry(lang, sourceID, sourceTitle, targetID, targetTitle,
						wantReason, wantHours, doneWhen, link, quiet)
				}
			} else if terminal {
				wantOK = true
				wantEntry = DoneEntry(lang, sourceID, sourceTitle, targetID, targetTitle,
					outcome, doneWhen, link, quiet)
			} else {
				wantRetry = true
			}
			if ok != wantOK || retry != wantRetry {
				t.Fatalf("EntryForSignal ok=%v retry=%v want %v/%v healthReason=%q terminal=%v now=%s",
					ok, retry, wantOK, wantRetry, healthReason, terminal, now)
			}
			if !wantOK {
				if !reflect.DeepEqual(got, prompts.SuperviseEntry{}) {
					t.Fatalf("dropped signal returned a non-zero entry: %+v", got)
				}
				return got, ok, retry
			}
			if !reflect.DeepEqual(got, wantEntry) {
				t.Fatalf("entry=%+v want %+v", got, wantEntry)
			}
			if got.ID != sourceID || got.Title != sourceTitle || got.Kind != Kind ||
				got.Link != link || got.Quiet != quiet || !slices.Equal(got.DoneWhen, doneWhen) {
				t.Fatalf("entry fields were not preserved: %+v", got)
			}
			if got.CoveredByDone == "" {
				t.Fatal("entry rendered empty CoveredByDone text")
			}
			if healthReason != "" {
				if got.Minutes != wantEntry.Minutes || got.Minutes < 60 || got.Minutes%60 != 0 {
					t.Fatalf("health entry minutes=%d want %d", got.Minutes, wantEntry.Minutes)
				}
				otherOutcome := "start_failed"
				if outcome == otherOutcome {
					otherOutcome = "done"
				}
				got2, ok2, retry2 := EntryForSignal(lang, sourceID, sourceTitle, targetID, targetTitle,
					healthReason, healthHours+7, storedKey, idle, park, parked, terminal,
					otherOutcome, doneWhen, link, quiet, now)
				if !ok2 || retry2 || !reflect.DeepEqual(got2, got) {
					t.Fatalf("health entry depended on terminal outcome or stored hours: %+v vs %+v", got2, got)
				}
			} else if got.Minutes != 0 {
				t.Fatalf("terminal entry minutes=%d want 0", got.Minutes)
			}
			return got, ok, retry
		}

		base := rapidInstant(t, "base")
		outcome := rapid.SampledFrom([]string{"done", "cancelled", "start_failed"}).Draw(t, "outcome")
		healthHours := rapid.IntRange(-5, 100).Draw(t, "health_hours")
		parkAt := base.Add(-5 * time.Hour)
		if e, ok, retry := check(ReasonLongPark, healthHours, EpisodeKey(parkAt), base.Add(-10*time.Minute), parkAt, base, true, false, outcome); !ok || retry || e.Minutes != 5*60 {
			t.Fatalf("mandatory long park entry = %+v ok=%v retry=%v", e, ok, retry)
		}
		idle := base.Add(-5 * time.Hour)
		if e, ok, retry := check(ReasonNoProgress, healthHours, "", idle, base.Add(-10*time.Hour), base, false, false, outcome); !ok || retry || e.Minutes != 5*60 {
			t.Fatalf("mandatory legacy no_progress entry = %+v ok=%v retry=%v", e, ok, retry)
		}
		if _, ok, retry := check(ReasonNoProgress, healthHours, "", base.Add(-10*time.Minute), time.Time{}, base, false, false, outcome); ok || retry {
			t.Fatalf("mandatory fresh health wake ok=%v retry=%v", ok, retry)
		}
		if _, ok, retry := check(ReasonNoProgress, healthHours, "", base.Add(-10*time.Hour), base.Add(-10*time.Hour), base, true, true, outcome); ok || retry {
			t.Fatalf("mandatory terminal health wake ok=%v retry=%v", ok, retry)
		}
		if _, ok, retry := check(ReasonNoProgress, healthHours, EpisodeKey(idle.Add(time.Microsecond)), idle, time.Time{}, base, false, false, outcome); ok || retry {
			t.Fatalf("mandatory mismatched health wake ok=%v retry=%v", ok, retry)
		}
		if e, ok, retry := check("", 0, "", idle, parkAt, base, false, true, outcome); !ok || retry || e.Minutes != 0 {
			t.Fatalf("mandatory terminal entry = %+v ok=%v retry=%v", e, ok, retry)
		}
		if e, ok, retry := check("", 0, "", idle, parkAt, base, false, false, outcome); ok || !retry || !reflect.DeepEqual(e, prompts.SuperviseEntry{}) {
			t.Fatalf("mandatory terminal retry = %+v ok=%v retry=%v", e, ok, retry)
		}

		sc := rapidHealthScenario(t, "entry")
		healthReason := rapid.SampledFrom([]string{"", "", ReasonLongPark, ReasonNoProgress, "other"}).Draw(t, "health_reason")
		var storedKey string
		if healthReason != "" {
			switch rapid.IntRange(0, 3).Draw(t, "stored_mode") {
			case 1:
				storedKey = EpisodeKey(sc.now.Add(-5 * time.Hour))
			case 2:
				storedKey = EpisodeKey(sc.now.Add(-5*time.Hour + time.Microsecond))
			case 3:
				storedKey = "health@bogus"
			}
		}
		check(healthReason, healthHours, storedKey, sc.idleSince, sc.parkAt, sc.now, sc.parked, sc.terminal, outcome)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidRecipientMatchesPrecedence(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(supervisor, origin, background, main string, leaderRef bool) string {
			t.Helper()
			got := Recipient(supervisor, origin, background, main, leaderRef)
			want := specRecipient(supervisor, origin, background, main, leaderRef)
			if got != want {
				t.Fatalf("Recipient(%q,%q,%q,%q,%v)=%q want %q", supervisor, origin, background, main, leaderRef, got, want)
			}
			if got != "" && got == background && got != main {
				t.Fatalf("recipient returned the background supervisor: %q", got)
			}
			return got
		}

		if got := check("sup", "orig", "bg", "main", false); got != "sup" {
			t.Fatalf("supervisor precedence = %q", got)
		}
		if got := check("sup", "orig", "bg", "main", true); got != "" {
			t.Fatalf("leader reference routing = %q", got)
		}
		if got := check("", "orig", "bg", "main", false); got != "orig" {
			t.Fatalf("origin fallback = %q", got)
		}
		if got := check("bg", "", "bg", "main", false); got != "main" {
			t.Fatalf("background supervisor skip = %q", got)
		}
		if got := check("", "bg", "bg", "main", false); got != "main" {
			t.Fatalf("background origin skip = %q", got)
		}
		if got := check("bg", "bg", "bg", "main", true); got != "main" {
			t.Fatalf("all background fallback = %q", got)
		}

		supervisor := rapid.SampledFrom([]string{"", "a", "b", "bg", "lead"}).Draw(t, "supervisor")
		origin := rapid.SampledFrom([]string{"", "o1", "o2", "bg"}).Draw(t, "origin")
		background := rapid.SampledFrom([]string{"bg", "bg", "other"}).Draw(t, "background")
		main := rapid.SampledFrom([]string{"main", "bg", ""}).Draw(t, "main")
		leaderRef := rapid.Bool().Draw(t, "leader_ref")
		check(supervisor, origin, background, main, leaderRef)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidAgeHoursMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		idleSince := rapidInstant(t, "idle")
		check := func(age time.Duration) int {
			t.Helper()
			now := idleSince.Add(age)
			got := AgeHours(idleSince, now)
			want := specAgeHours(idleSince, now)
			if got != want || got < 1 {
				t.Fatalf("AgeHours(age=%s)=%d want %d", age, got, want)
			}
			later := now.Add(rapid.SampledFrom([]time.Duration{
				0, time.Nanosecond, time.Second, time.Minute, time.Hour, 24 * time.Hour,
			}).Draw(t, "delta"))
			if laterAge := AgeHours(idleSince, later); laterAge < got {
				t.Fatalf("AgeHours decreased with later now: %d -> %d", got, laterAge)
			}
			return got
		}

		if got := check(30 * time.Minute); got != 1 {
			t.Fatalf("sub-hour age = %d, want 1", got)
		}
		if got := check(time.Hour); got != 1 {
			t.Fatalf("exact hour age = %d, want 1", got)
		}
		if got := check(time.Hour + time.Nanosecond); got != 1 {
			t.Fatalf("hour plus nanosecond age = %d, want 1", got)
		}
		if got := check(2*time.Hour - time.Nanosecond); got != 1 {
			t.Fatalf("just under two hours age = %d, want 1", got)
		}
		if got := check(2 * time.Hour); got != 2 {
			t.Fatalf("two hours age = %d, want 2", got)
		}
		if got := check(24 * time.Hour); got != 24 {
			t.Fatalf("24 hours age = %d, want 24", got)
		}
		if got := check(-time.Hour); got != 1 {
			t.Fatalf("negative age = %d, want 1", got)
		}

		age := rapid.SampledFrom([]time.Duration{
			-2 * time.Hour, -time.Nanosecond, 0, time.Nanosecond, 30 * time.Minute,
			time.Hour - time.Nanosecond, time.Hour, time.Hour + time.Nanosecond,
			2*time.Hour - time.Nanosecond, 2 * time.Hour, 7*time.Hour + 20*time.Minute,
			23 * time.Hour, 24 * time.Hour, 100 * time.Hour,
		}).Draw(t, "age")
		if rapid.Bool().Draw(t, "random_age") {
			age = time.Duration(rapid.Int64Range(-24*3600*1e9, 240*3600*1e9).Draw(t, "age_ns"))
		}
		check(age)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}
