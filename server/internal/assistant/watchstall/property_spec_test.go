package watchstall

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Independent specifications used by the property tests in this package. They state the
// contracts in deadline and state-machine terms so the tests do not reuse the production
// decision functions as their own oracle.

func specGuardOn(c Settings) bool {
	return c.v.WatchStallGuard == nil || *c.v.WatchStallGuard
}

func specMaxWaitMinutes(c Settings) int {
	const def = 240
	if c.v.WatchMaxWaitMinutes == nil {
		return def
	}
	if v := *c.v.WatchMaxWaitMinutes; v >= 0 && v <= 1440 {
		return v
	}
	return def
}

func specStallAfterMinutes(c Settings) int {
	const def = 90
	if c.v.WatchStallAfterMinutes == nil {
		return def
	}
	if v := *c.v.WatchStallAfterMinutes; v >= 0 && v <= 1440 {
		return v
	}
	return def
}

func specEscalateMinutes(c Settings) int {
	const def = 30
	if c.v.WatchStallEscalateMinutes == nil {
		return def
	}
	if v := *c.v.WatchStallEscalateMinutes; v >= 1 && v <= 120 {
		return v
	}
	return def
}

func specBounds(c Settings, w db.ParkWatchCondition) (maxWait, stallAfter time.Duration) {
	switch {
	case w.MaxWaitS > 0:
		maxWait = time.Duration(w.MaxWaitS) * time.Second
	case w.MaxWaitS == 0:
		if m := specMaxWaitMinutes(c); m > 0 {
			maxWait = time.Duration(m) * time.Minute
		}
	}
	switch {
	case w.StallAfterS > 0:
		stallAfter = time.Duration(w.StallAfterS) * time.Second
	case w.StallAfterS == 0:
		if m := specStallAfterMinutes(c); m > 0 {
			stallAfter = time.Duration(m) * time.Minute
		}
	}
	return maxWait, stallAfter
}

func specStamp(at time.Time) string {
	return at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

func specHashPrefix(hash string) string {
	trimmed := strings.TrimSpace(hash)
	switch {
	case trimmed == "":
		return "nohash"
	case len(trimmed) > 12:
		return trimmed[:12]
	default:
		return trimmed
	}
}

func specMaxWaitKey(parkAt time.Time) string {
	return "watch_max_wait@" + specStamp(parkAt)
}

func specUnchangedKey(parkAt time.Time, hash string) string {
	return "watch_stall@" + specStamp(parkAt) + "@" + specHashPrefix(hash)
}

// specWatchStall states the stall contract from the observable deadlines: a hit owns its wake;
// the unchanged rule needs a successful stamped reading confirmed by a later successful poll;
// the unchanged rule outranks the park clock; both deadlines are inclusive.
func specWatchStall(parkAt time.Time, obs db.ParkWatchObservation, maxWait, stallAfter time.Duration, now time.Time) (stallDecision, bool) {
	if obs.Hit {
		return stallDecision{}, false
	}
	confirmed := obs.Failure == nil && !obs.CheckedAt.IsZero() && !obs.LastChangeAt.IsZero() && obs.CheckedAt.After(obs.LastChangeAt)
	if confirmed && stallAfter > 0 && !now.Before(obs.LastChangeAt.Add(stallAfter)) {
		return stallDecision{
			Kind: stallUnchanged, Since: obs.LastChangeAt, Elapsed: now.Sub(obs.LastChangeAt),
			Expected: stallAfter, Key: specUnchangedKey(parkAt, obs.Result.OutputHash),
		}, true
	}
	if maxWait > 0 && !parkAt.IsZero() && !now.Before(parkAt.Add(maxWait)) {
		return stallDecision{
			Kind: stallMaxWait, Since: parkAt, Elapsed: now.Sub(parkAt),
			Expected: maxWait, Key: specMaxWaitKey(parkAt),
		}, true
	}
	return stallDecision{}, false
}

func specAgeHours(idleSince, now time.Time) int {
	age := now.Sub(idleSince)
	if age < time.Hour {
		return 1
	}
	return int(age / time.Hour)
}

func specHealthFire(idleSince, parkAt, now time.Time, parked, terminal bool, after time.Duration) (bool, string, time.Time) {
	if after <= 0 {
		after = DefaultHealthAfter
	}
	if terminal || now.IsZero() {
		return false, "", time.Time{}
	}
	if parked && !parkAt.IsZero() && !now.Before(parkAt.Add(after)) {
		return true, ReasonLongPark, parkAt
	}
	if !idleSince.IsZero() && !now.Before(idleSince.Add(after)) {
		return true, ReasonNoProgress, idleSince
	}
	return false, "", time.Time{}
}

func specHealthDelivery(reason string, hours int, storedEpisodeKey string, idleSince, parkAt time.Time, parked, targetTerminal bool, now time.Time) (string, int, bool) {
	if targetTerminal || now.IsZero() {
		return "", 0, false
	}
	fire, liveReason, liveEpisode := specHealthFire(idleSince, parkAt, now, parked, false, DefaultHealthAfter)
	if !fire {
		return "", 0, false
	}
	if storedEpisodeKey != "" && EpisodeKey(liveEpisode) != storedEpisodeKey {
		return "", 0, false
	}
	return liveReason, specAgeHours(liveEpisode, now), true
}

func specMarkerKey(targetID, sourceID string, episode time.Time) string {
	return "covered_by_health:" + strings.TrimSpace(targetID) + ":" + "health@" + specStamp(episode) + ":source:" + strings.TrimSpace(sourceID)
}

type healthScenario struct {
	idleSince, parkAt, now time.Time
	parked, terminal       bool
	after                  time.Duration
	shape                  string
}

func rapidHealthScenario(t *rapid.T, name string) healthScenario {
	after := rapidBound(t, name+"_after")
	effectiveAfter := after
	if effectiveAfter <= 0 {
		effectiveAfter = DefaultHealthAfter
	}
	now := rapidInstant(t, name+"_now")
	dueAge := rapid.SampledFrom([]time.Duration{
		effectiveAfter, effectiveAfter + time.Nanosecond, effectiveAfter + time.Hour, effectiveAfter + 5*time.Hour,
	}).Draw(t, name+"_due_age")
	underAge := time.Duration(0)
	if effectiveAfter > time.Nanosecond {
		underAge = rapid.SampledFrom([]time.Duration{0, effectiveAfter - time.Nanosecond}).Draw(t, name+"_under_age")
	}
	switch rapid.IntRange(0, 6).Draw(t, name+"_shape") {
	case 0:
		return healthScenario{idleSince: now.Add(-underAge), parkAt: now.Add(-dueAge), now: now, parked: true, after: after, shape: "long_park"}
	case 1:
		return healthScenario{idleSince: now.Add(-dueAge), parkAt: now.Add(-dueAge), now: now, after: after, shape: "no_progress"}
	case 2:
		return healthScenario{idleSince: now.Add(-dueAge), parkAt: now.Add(-underAge), now: now, parked: true, after: after, shape: "recent_park_old_idle"}
	case 3:
		return healthScenario{idleSince: now.Add(-underAge), now: now, after: after, shape: "fresh"}
	case 4:
		return healthScenario{idleSince: now.Add(-dueAge), parkAt: now.Add(-dueAge), now: now, parked: true, terminal: true, after: after, shape: "terminal"}
	case 5:
		return healthScenario{
			idleSince: rapidMaybeInstant(t, name+"_idle"), parkAt: rapidMaybeInstant(t, name+"_park"),
			parked: rapid.Bool().Draw(t, name+"_parked"), terminal: rapid.Bool().Draw(t, name+"_terminal"),
			after: after, shape: "zero_now",
		}
	default:
		return healthScenario{
			idleSince: rapidMaybeInstant(t, name+"_idle"), parkAt: rapidMaybeInstant(t, name+"_park"),
			now: rapidMaybeInstant(t, name+"_now"), parked: rapid.Bool().Draw(t, name+"_parked"),
			terminal: rapid.Bool().Draw(t, name+"_terminal"), after: after, shape: "arbitrary",
		}
	}
}

func specRecipient(supervisor, origin, background, main string, leaderRef bool) string {
	if supervisor != "" && supervisor != background {
		if leaderRef {
			return ""
		}
		return supervisor
	}
	if origin != "" && origin != background {
		return origin
	}
	return main
}

func specClipOneLine(s string, n int) string {
	oneLine := strings.Join(strings.Fields(s), " ")
	runes := []rune(oneLine)
	if len(runes) <= n {
		return oneLine
	}
	return string(runes[:n]) + string(rune(0x2026))
}

// Generators shared by the property tests.

func rapidInstant(t *rapid.T, name string) time.Time {
	sec := rapid.Int64Range(1_700_000_000, 1_800_000_000).Draw(t, name+"_sec")
	nsec := rapid.Int64Range(0, int64(time.Second)-1).Draw(t, name+"_nsec")
	return time.Unix(sec, nsec).UTC()
}

func rapidMaybeInstant(t *rapid.T, name string) time.Time {
	return rapid.OneOf(
		rapid.Just(time.Time{}),
		rapid.Custom(func(t *rapid.T) time.Time { return rapidInstant(t, name+"_value") }),
	).Draw(t, name)
}

func rapidBound(t *rapid.T, name string) time.Duration {
	return rapid.SampledFrom([]time.Duration{
		-time.Hour, -time.Nanosecond, 0, time.Nanosecond, time.Second,
		30 * time.Minute, 90 * time.Minute, 4 * time.Hour, 24 * time.Hour,
	}).Draw(t, name)
}

func rapidOptInt(t *rapid.T, name string, values []int) *int {
	gen := rapid.OneOf(rapid.SampledFrom(values), rapid.IntRange(-5000, 5000))
	return rapid.OneOf(
		rapid.Just((*int)(nil)),
		rapid.Map(gen, func(v int) *int { return &v }),
	).Draw(t, name)
}

func rapidOptBool(t *rapid.T, name string) *bool {
	return rapid.OneOf(
		rapid.Just((*bool)(nil)),
		rapid.Map(rapid.Bool(), func(v bool) *bool { return &v }),
	).Draw(t, name)
}

func rapidSettings(t *rapid.T, name string) Settings {
	return Settings{stored{
		WatchStallGuard:           rapidOptBool(t, name+"_guard"),
		WatchMaxWaitMinutes:       rapidOptInt(t, name+"_max", []int{-1441, -3, -1, 0, 1, 29, 30, 90, 120, 121, 240, 1440, 1441, 99999}),
		WatchStallAfterMinutes:    rapidOptInt(t, name+"_stall", []int{-1441, -3, -1, 0, 1, 29, 30, 90, 120, 121, 240, 1440, 1441, 99999}),
		WatchStallEscalateMinutes: rapidOptInt(t, name+"_esc", []int{-3, -1, 0, 1, 2, 30, 119, 120, 121, 99999}),
	}}
}

func rapidWatchCondition(t *rapid.T, name string) db.ParkWatchCondition {
	return db.ParkWatchCondition{
		MaxWaitS:    rapid.SampledFrom([]int{-10, -2, -1, 0, 1, 59, 60, 1800, 3600, 14400, 86400, 30 * 86400, 30*86400 + 1}).Draw(t, name+"_max_s"),
		StallAfterS: rapid.SampledFrom([]int{-10, -2, -1, 0, 1, 59, 60, 600, 1800, 3600, 14400, 86400, 30 * 86400, 30*86400 + 1}).Draw(t, name+"_stall_s"),
	}
}

func rapidText(t *rapid.T, name string, maxRunes int) string {
	return rapid.StringOfN(rapid.SampledFrom([]rune("ab cd\nef\tgh-.:")), 0, maxRunes, maxRunes).Draw(t, name)
}

func rapidID(t *rapid.T, name string) string {
	return rapid.StringOfN(rapid.SampledFrom([]rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-")), 0, 8, 8).Draw(t, name)
}

func rapidSpacedID(t *rapid.T, name string) string {
	core := rapidID(t, name+"_core")
	if !rapid.Bool().Draw(t, name+"_padded") {
		return core
	}
	left := rapid.SampledFrom([]string{" ", "\t"}).Draw(t, name+"_left")
	right := rapid.SampledFrom([]string{" ", "\t"}).Draw(t, name+"_right")
	return left + core + right
}

func rapidObservation(t *rapid.T, name string) db.ParkWatchObservation {
	var failure *assistantwire.TodoWaitWatchFailure
	if rapid.Bool().Draw(t, name+"_failed") {
		failure = &assistantwire.TodoWaitWatchFailure{
			Code:    assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
			Message: "boom",
		}
	}
	return db.ParkWatchObservation{
		CheckedAt:    rapidMaybeInstant(t, name+"_checked"),
		LastChangeAt: rapidMaybeInstant(t, name+"_change"),
		Result: proto.RoutineCheckResult{
			OutputHash: rapidID(t, name+"_hash"),
			Summary:    rapidText(t, name+"_summary", 350),
			Reason:     rapidText(t, name+"_reason", 250),
		},
		Failure: failure,
		Hit:     rapid.Bool().Draw(t, name+"_hit"),
	}
}
