package watchstall

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func sameOptInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameOptBool(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameSettingsValues(a, b Settings) bool {
	return sameOptBool(a.v.WatchStallGuard, b.v.WatchStallGuard) &&
		sameOptInt(a.v.WatchMaxWaitMinutes, b.v.WatchMaxWaitMinutes) &&
		sameOptInt(a.v.WatchStallAfterMinutes, b.v.WatchStallAfterMinutes) &&
		sameOptInt(a.v.WatchStallEscalateMinutes, b.v.WatchStallEscalateMinutes)
}

func specValidateWrite(maxWait, stallAfter, escalate *int) string {
	if maxWait != nil && (*maxWait < 0 || *maxWait > 1440) {
		return "watch_max_wait_minutes must be an integer from 0 to 1440"
	}
	if stallAfter != nil && (*stallAfter < 0 || *stallAfter > 1440) {
		return "watch_stall_after_minutes must be an integer from 0 to 1440"
	}
	if escalate != nil && (*escalate < 1 || *escalate > 120) {
		return "watch_stall_escalate_minutes must be an integer from 1 to 120"
	}
	return ""
}

func TestRapidSettingsResolutionMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(cfg Settings, watch db.ParkWatchCondition) {
			t.Helper()
			if GuardOn(cfg) != specGuardOn(cfg) {
				t.Fatalf("GuardOn=%v want %v for %+v", GuardOn(cfg), specGuardOn(cfg), cfg)
			}
			if got, want := MaxWaitMinutes(cfg), specMaxWaitMinutes(cfg); got != want || got < 0 || got > MaxWaitMaxMinutes {
				t.Fatalf("MaxWaitMinutes=%d want %d (cfg=%+v)", got, want, cfg)
			}
			if got, want := StallAfterMinutes(cfg), specStallAfterMinutes(cfg); got != want || got < 0 || got > StallAfterMaxMinutes {
				t.Fatalf("StallAfterMinutes=%d want %d (cfg=%+v)", got, want, cfg)
			}
			if got, want := EscalateMinutes(cfg), specEscalateMinutes(cfg); got != want || got < EscalateMinMinutes || got > EscalateMaxMinutes {
				t.Fatalf("EscalateMinutes=%d want %d (cfg=%+v)", got, want, cfg)
			}
			if got, want := EscalateDuration(cfg), time.Duration(specEscalateMinutes(cfg))*time.Minute; got != want {
				t.Fatalf("EscalateDuration=%s want %s", got, want)
			}
			proj := Projection(cfg)
			wantProj := View{
				WatchStallGuard:          specGuardOn(cfg),
				WatchMaxWaitMinutes:      specMaxWaitMinutes(cfg),
				WatchStallAfterMinutes:   specStallAfterMinutes(cfg),
				WatchStallEscalateMinute: specEscalateMinutes(cfg),
			}
			if proj != wantProj {
				t.Fatalf("Projection=%+v want %+v", proj, wantProj)
			}
			maxWait, stallAfter := Bounds(cfg, watch)
			wantMax, wantStall := specBounds(cfg, watch)
			if maxWait != wantMax || stallAfter != wantStall || maxWait < 0 || stallAfter < 0 {
				t.Fatalf("Bounds=(%s,%s) want (%s,%s) cfg=%+v watch=%+v", maxWait, stallAfter, wantMax, wantStall, cfg, watch)
			}
			wantValues := map[string]int{
				"watch_max_wait_minutes":       specMaxWaitMinutes(cfg),
				"watch_stall_after_minutes":    specStallAfterMinutes(cfg),
				"watch_stall_escalate_minutes": specEscalateMinutes(cfg),
			}
			for _, name := range IntNames {
				got := IntValue(cfg, name)
				if got != wantValues[name] {
					t.Fatalf("IntValue(%q)=%d want %d (cfg=%+v)", name, got, wantValues[name], cfg)
				}
				lo, hi := IntRange(name)
				if got < lo || got > hi {
					t.Fatalf("IntValue(%q)=%d outside IntRange [%d,%d]", name, got, lo, hi)
				}
			}
		}

		off, on := false, true
		check(Settings{}, db.ParkWatchCondition{})
		check(Settings{stored{WatchMaxWaitMinutes: intPtr(0), WatchStallAfterMinutes: intPtr(0)}}, db.ParkWatchCondition{})
		check(Settings{stored{WatchStallGuard: &off}}, db.ParkWatchCondition{MaxWaitS: -1, StallAfterS: -1})
		check(Settings{stored{WatchStallGuard: &on}}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 60})
		check(Settings{stored{
			WatchMaxWaitMinutes:       intPtr(-1),
			WatchStallAfterMinutes:    intPtr(1441),
			WatchStallEscalateMinutes: intPtr(0),
		}}, db.ParkWatchCondition{})
		check(Settings{stored{
			WatchMaxWaitMinutes:       intPtr(120),
			WatchStallAfterMinutes:    intPtr(30),
			WatchStallEscalateMinutes: intPtr(15),
		}}, db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 60})
		check(Settings{}, db.ParkWatchCondition{MaxWaitS: -1, StallAfterS: 1800})
		if MaxWaitMinutes(Settings{stored{WatchMaxWaitMinutes: intPtr(0)}}) != 0 ||
			StallAfterMinutes(Settings{stored{WatchStallAfterMinutes: intPtr(0)}}) != 0 {
			t.Fatal("explicit zero settings must disable the detectors")
		}
		if maxWait, stallAfter := Bounds(Settings{}, db.ParkWatchCondition{MaxWaitS: -1, StallAfterS: -1}); maxWait != 0 || stallAfter != 0 {
			t.Fatalf("per-watch off bounds = (%s,%s), want zero", maxWait, stallAfter)
		}

		check(rapidSettings(t, "cfg"), rapidWatchCondition(t, "watch"))
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidValidateWriteMatchesSpecAndRanges(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(maxWait, stallAfter, escalate *int) {
			t.Helper()
			got := settingsFromPointers(maxWait, stallAfter, escalate).Invalid()
			want := specValidateWrite(maxWait, stallAfter, escalate)
			if got != want {
				t.Fatalf("Invalid(%v,%v,%v)=%q want %q", maxWait, stallAfter, escalate, got, want)
			}
			if got != "" {
				return
			}
			cfg := settingsFromPointers(maxWait, stallAfter, escalate)
			for name, ptr := range map[string]*int{
				"watch_max_wait_minutes":       maxWait,
				"watch_stall_after_minutes":    stallAfter,
				"watch_stall_escalate_minutes": escalate,
			} {
				if ptr == nil {
					continue
				}
				if v := IntValue(cfg, name); v != *ptr {
					t.Fatalf("accepted %s=%d but IntValue=%d", name, *ptr, v)
				}
				if lo, hi := IntRange(name); *ptr < lo || *ptr > hi {
					t.Fatalf("accepted %s=%d outside [%d,%d]", name, *ptr, lo, hi)
				}
			}
		}

		check(nil, nil, nil)
		check(intPtr(240), intPtr(90), intPtr(30))
		check(intPtr(0), intPtr(0), intPtr(1))
		check(intPtr(1440), intPtr(1440), intPtr(120))
		check(intPtr(-1), nil, nil)
		check(intPtr(1441), nil, nil)
		check(nil, intPtr(-1), nil)
		check(nil, intPtr(1441), nil)
		check(nil, nil, intPtr(0))
		check(nil, nil, intPtr(-1))
		check(nil, nil, intPtr(121))
		check(intPtr(2000), intPtr(2000), intPtr(200))
		check(nil, intPtr(2000), intPtr(200))

		cfg := rapidSettings(t, "cfg")
		check(cfg.v.WatchMaxWaitMinutes, cfg.v.WatchStallAfterMinutes, cfg.v.WatchStallEscalateMinutes)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidApplyPatchMatchesSpec(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		check := func(dst, patch Settings) {
			t.Helper()
			beforeDst := dst
			beforePatch := patch
			ApplyPatch(&dst, &patch)
			if !sameSettingsValues(patch, beforePatch) {
				t.Fatalf("ApplyPatch mutated the patch: %+v -> %+v", beforePatch, patch)
			}
			want := beforeDst
			if patch.v.WatchStallGuard != nil {
				want.v.WatchStallGuard = patch.v.WatchStallGuard
			}
			if patch.v.WatchMaxWaitMinutes != nil {
				want.v.WatchMaxWaitMinutes = patch.v.WatchMaxWaitMinutes
			}
			if patch.v.WatchStallAfterMinutes != nil {
				want.v.WatchStallAfterMinutes = patch.v.WatchStallAfterMinutes
			}
			if patch.v.WatchStallEscalateMinutes != nil {
				want.v.WatchStallEscalateMinutes = patch.v.WatchStallEscalateMinutes
			}
			if !sameSettingsValues(dst, want) {
				t.Fatalf("ApplyPatch result %+v want %+v", dst, want)
			}
			if Projection(dst) != (View{
				WatchStallGuard:          specGuardOn(dst),
				WatchMaxWaitMinutes:      specMaxWaitMinutes(dst),
				WatchStallAfterMinutes:   specStallAfterMinutes(dst),
				WatchStallEscalateMinute: specEscalateMinutes(dst),
			}) {
				t.Fatalf("projection after patch disagrees with spec: %+v", Projection(dst))
			}
			ApplyPatch(&dst, &patch)
			if !sameSettingsValues(dst, want) {
				t.Fatalf("second ApplyPatch changed the destination: %+v want %+v", dst, want)
			}
		}

		dst := rapidSettings(t, "dst")
		beforeNil := dst
		ApplyPatch(&dst, nil)
		if !sameSettingsValues(dst, beforeNil) {
			t.Fatalf("nil patch changed destination: %+v -> %+v", beforeNil, dst)
		}
		check(rapidSettings(t, "empty_dst"), Settings{})
		check(rapidSettings(t, "partial_dst"), Settings{stored{WatchStallAfterMinutes: intPtr(30)}})
		off := false
		check(rapidSettings(t, "full_dst"), Settings{stored{
			WatchStallGuard:           &off,
			WatchMaxWaitMinutes:       intPtr(0),
			WatchStallAfterMinutes:    intPtr(0),
			WatchStallEscalateMinutes: intPtr(120),
		}})
		check(rapidSettings(t, "random_dst"), rapidSettings(t, "patch"))
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidMaxWaitBeforeUntilAndEscalateAfter(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		checkBefore := func(maxWaitS int, remaining time.Duration) {
			t.Helper()
			got := MaxWaitBeforeUntil(maxWaitS, remaining)
			want := maxWaitS <= 0 || time.Duration(maxWaitS)*time.Second < remaining
			if got != want {
				t.Fatalf("MaxWaitBeforeUntil(%d,%s)=%v want %v", maxWaitS, remaining, got, want)
			}
			if maxWaitS > 0 {
				bound := time.Duration(maxWaitS) * time.Second
				if got && remaining <= bound {
					t.Fatalf("accepted max_wait_s=%d with remaining=%s", maxWaitS, remaining)
				}
				if !got && remaining > bound {
					t.Fatalf("rejected max_wait_s=%d with remaining=%s", maxWaitS, remaining)
				}
			}
		}
		checkAfter := func(overrideSeconds int, fallback time.Duration) {
			t.Helper()
			got := EscalateAfter(overrideSeconds, fallback)
			if overrideSeconds > 0 {
				if want := time.Duration(overrideSeconds) * time.Second; got != want {
					t.Fatalf("EscalateAfter(%d,%s)=%s want %s", overrideSeconds, fallback, got, want)
				}
			} else if got != fallback {
				t.Fatalf("EscalateAfter(%d,%s)=%s want fallback %s", overrideSeconds, fallback, got, fallback)
			}
		}

		checkBefore(0, -time.Hour)
		checkBefore(-1, 0)
		checkBefore(3600, 2*time.Hour)
		checkBefore(3600, time.Hour)
		checkBefore(1, time.Second)
		checkBefore(1, time.Second+time.Nanosecond)
		checkAfter(0, 10*time.Minute)
		checkAfter(-5, 10*time.Minute)
		checkAfter(1, 10*time.Minute)
		checkAfter(120, 10*time.Minute)

		maxWaitS := rapid.SampledFrom([]int{
			-1000000, -10, -2, -1, 0, 1, 59, 60, 3600, 14400, 30 * 86400, 30*86400 + 1, 1000000000,
		}).Draw(t, "max_wait_s")
		remaining := rapid.SampledFrom([]time.Duration{
			-30 * 24 * time.Hour, -time.Hour, -time.Nanosecond, 0, time.Nanosecond,
			time.Minute, time.Hour, 4 * time.Hour, 30 * 24 * time.Hour,
		}).Draw(t, "remaining")
		if rapid.Bool().Draw(t, "random_remaining") {
			remaining = time.Duration(rapid.Int64Range(-1_000_000_000_000, 1_000_000_000_000).Draw(t, "remaining_ns"))
		}
		checkBefore(maxWaitS, remaining)
		overrideSeconds := rapid.SampledFrom([]int{-10, -1, 0, 1, 59, 60, 120, 3600, 86400}).Draw(t, "override")
		fallback := rapid.SampledFrom([]time.Duration{
			-time.Hour, 0, time.Second, 5 * time.Minute, 30 * time.Minute, 24 * time.Hour,
		}).Draw(t, "fallback")
		checkAfter(overrideSeconds, fallback)
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestRapidIntHelperNamesAndRanges(t *testing.T) {
	ran := 0
	rapid.Check(t, func(t *rapid.T) {
		ran++
		checkKeys := func(name string) {
			t.Helper()
			bad, unchanged, change, saved := IntKeys(name)
			const prefix = "assistant-settings_tool."
			wantBad := prefix + "bad_" + name
			wantUnchanged := prefix + name + "_unchanged"
			wantChange := prefix + "change_" + name
			wantSaved := prefix + name + "_saved"
			if bad != wantBad || unchanged != wantUnchanged || change != wantChange || saved != wantSaved {
				t.Fatalf("IntKeys(%q)=(%q,%q,%q,%q)", name, bad, unchanged, change, saved)
			}
			if got, want := CatalogKey(name), "assistant."+name; got != want {
				t.Fatalf("CatalogKey(%q)=%q want %q", name, got, want)
			}
		}
		checkRegistered := func(name string, cfg Settings) {
			t.Helper()
			lo, hi := IntRange(name)
			switch name {
			case "watch_max_wait_minutes":
				if lo != 0 || hi != MaxWaitMaxMinutes {
					t.Fatalf("IntRange(%q)=(%d,%d)", name, lo, hi)
				}
				if got, want := IntValue(cfg, name), specMaxWaitMinutes(cfg); got != want {
					t.Fatalf("IntValue(%q)=%d want %d", name, got, want)
				}
			case "watch_stall_after_minutes":
				if lo != 0 || hi != StallAfterMaxMinutes {
					t.Fatalf("IntRange(%q)=(%d,%d)", name, lo, hi)
				}
				if got, want := IntValue(cfg, name), specStallAfterMinutes(cfg); got != want {
					t.Fatalf("IntValue(%q)=%d want %d", name, got, want)
				}
			case "watch_stall_escalate_minutes":
				if lo != EscalateMinMinutes || hi != EscalateMaxMinutes {
					t.Fatalf("IntRange(%q)=(%d,%d) want escalation range", name, lo, hi)
				}
				if got, want := IntValue(cfg, name), specEscalateMinutes(cfg); got != want {
					t.Fatalf("IntValue(%q)=%d want %d", name, got, want)
				}
			default:
				t.Fatalf("checkRegistered called with unregistered name %q", name)
			}
		}
		checkUnknown := func(name string, cfg Settings) {
			t.Helper()
			requirePanicContains(t, "no watch-stall number "+name, func() { IntRange(name) })
			requirePanicContains(t, "no watch-stall number "+name, func() { IntValue(cfg, name) })
		}
		registered := func(name string) bool {
			for _, known := range IntNames {
				if name == known {
					return true
				}
			}
			return false
		}

		cfg := rapidSettings(t, "cfg")
		for _, name := range IntNames {
			checkKeys(name)
			checkRegistered(name, cfg)
		}
		for _, name := range []string{"unknown_setting", rapidText(t, "name", 24)} {
			checkKeys(name)
			if registered(name) {
				checkRegistered(name, cfg)
				continue
			}
			checkUnknown(name, cfg)
		}
	})
	if ran == 0 {
		t.Fatal("property did not run")
	}
}

func TestIntNamesAndProjectionSnapshot(t *testing.T) {
	if want := []string{"watch_max_wait_minutes", "watch_stall_after_minutes", "watch_stall_escalate_minutes"}; !reflect.DeepEqual(IntNames, want) {
		t.Fatalf("IntNames = %v, want %v", IntNames, want)
	}
	off := false
	cfg := Settings{stored{
		WatchStallGuard:           &off,
		WatchMaxWaitMinutes:       intPtr(0),
		WatchStallAfterMinutes:    intPtr(1440),
		WatchStallEscalateMinutes: intPtr(120),
	}}
	if got, want := Projection(cfg), (View{
		WatchStallGuard: false, WatchMaxWaitMinutes: 0,
		WatchStallAfterMinutes: 1440, WatchStallEscalateMinute: 120,
	}); got != want {
		t.Fatalf("Projection = %+v, want %+v", got, want)
	}
	if bad, unchanged, change, saved := IntKeys("watch_max_wait_minutes"); [4]string{bad, unchanged, change, saved} != [4]string{
		"assistant-settings_tool.bad_watch_max_wait_minutes",
		"assistant-settings_tool.watch_max_wait_minutes_unchanged",
		"assistant-settings_tool.change_watch_max_wait_minutes",
		"assistant-settings_tool.watch_max_wait_minutes_saved",
	} {
		t.Fatalf("IntKeys = %q/%q/%q/%q", bad, unchanged, change, saved)
	}
}
